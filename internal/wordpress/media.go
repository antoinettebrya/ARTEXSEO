package wordpress

import (
	"context"
	"encoding/json"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MediaContract = "WordPressMedia@1"
	MaxMediaBytes = 1 << 20
)

var mediaAssetPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type MediaCommand struct {
	Contract           string `json:"contract_version"`
	ID                 string `json:"media_operation_id"`
	Site               string `json:"site_id"`
	Remote             string `json:"remote_site_identity"`
	Connection         string `json:"connection_id"`
	ConnectionRevision int    `json:"connection_revision"`
	Capability         string `json:"capability_version"`
	Task               string `json:"task_id"`
	Admission          string `json:"topic_admission_id,omitempty"`
	Approval           string `json:"approval_id"`
	ApprovalVersion    int    `json:"approval_version"`
	Path               string `json:"path"`
	Manifest           string `json:"manifest_sha256"`
	Asset              string `json:"asset_id"`
	SHA256             string `json:"asset_sha256"`
	Width              int    `json:"width"`
	Height             int    `json:"height"`
	Alt                string `json:"alt"`
	Data               []byte `json:"data"`
}

func (m MediaCommand) Valid() bool {
	return m.Contract == MediaContract && ValidID(m.ID) && m.Site != "" && ValidID(m.Remote) &&
		ValidID(m.Connection) && m.ConnectionRevision > 0 && ValidHash(m.Capability) && ValidID(m.Task) &&
		(m.Admission == "" || ValidID(m.Admission)) &&
		ValidID(m.Approval) && m.ApprovalVersion == 1 && ValidReleasePath(m.Path) && ValidHash(m.Manifest) &&
		mediaAssetPattern.MatchString(m.Asset) && m.SHA256 == Hash(m.Data) && len(m.Data) > 0 &&
		len(m.Data) <= MaxMediaBytes && m.Width > 0 && m.Width <= 4096 && m.Height > 0 && m.Height <= 4096 &&
		utf8.ValidString(m.Alt) && utf8.RuneCountInString(m.Alt) <= 125 && !strings.ContainsAny(m.Alt, "<>") &&
		!strings.ContainsFunc(m.Alt, unicode.IsControl)
}

type MediaSize struct {
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"source_url"`
}

type MediaReceipt struct {
	Contract           string               `json:"contract_version"`
	ID                 string               `json:"media_operation_id"`
	PayloadHash        string               `json:"payload_hash"`
	Site               string               `json:"site_id"`
	Remote             string               `json:"remote_site_identity"`
	Connection         string               `json:"connection_id"`
	ConnectionRevision int                  `json:"connection_revision"`
	Capability         string               `json:"capability_version"`
	Task               string               `json:"task_id"`
	Admission          string               `json:"topic_admission_id,omitempty"`
	Approval           string               `json:"approval_id"`
	ApprovalVersion    int                  `json:"approval_version"`
	Path               string               `json:"path"`
	Manifest           string               `json:"manifest_sha256"`
	Asset              string               `json:"asset_id"`
	SHA256             string               `json:"asset_sha256"`
	Alt                string               `json:"alt"`
	URL                string               `json:"source_url"`
	State              string               `json:"state"`
	Author             int64                `json:"user_id"`
	AttachmentID       int64                `json:"attachment_id"`
	Width              int                  `json:"width"`
	Height             int                  `json:"height"`
	Size               int                  `json:"byte_size"`
	Sizes              map[string]MediaSize `json:"sizes,omitempty"`
}

func (r MediaReceipt) BoundTo(command MediaCommand, raw []byte) bool {
	return (r.State == "pending" || r.State == "complete") && r.Contract == MediaContract && r.ID == command.ID &&
		r.PayloadHash == Hash(raw) && r.Site == command.Site && r.Remote == command.Remote &&
		r.Connection == command.Connection && r.ConnectionRevision == command.ConnectionRevision &&
		r.Capability == command.Capability && r.Task == command.Task && r.Approval == command.Approval &&
		r.Admission == command.Admission &&
		r.ApprovalVersion == command.ApprovalVersion && r.Path == command.Path && r.Manifest == command.Manifest &&
		r.Asset == command.Asset && r.SHA256 == command.SHA256 && r.Alt == command.Alt &&
		r.Width == command.Width && r.Height == command.Height && r.Size == len(command.Data) &&
		r.Author > 0 && r.AttachmentID > 0 && r.URL != ""
}

func (r MediaReceipt) Matches(command MediaCommand, raw []byte) bool {
	return r.State == "complete" && r.BoundTo(command, raw)
}

func (c Connector) SendMedia(ctx context.Context, command MediaCommand, raw []byte, claim string, issued, expires time.Time) error {
	if command.Site != c.site || !command.Valid() || claim == "" || expires.Sub(issued) > 8*time.Second || !expires.After(issued) {
		return ErrInvalid
	}
	start, end := issued.UnixMilli(), expires.UnixMilli()
	digest, fence := Hash(raw), Hash([]byte(claim))
	envelope, err := json.Marshal(struct {
		ID      string `json:"media_operation_id"`
		Fence   string `json:"fence"`
		Issued  int64  `json:"issued_ms"`
		Expires int64  `json:"expires_ms"`
		Hash    string `json:"payload_sha256"`
		Payload string `json:"payload"`
		MAC     string `json:"signature"`
	}{command.ID, fence, start, end, digest, string(raw), signature(c.key, MediaContract, command.ID, c.site, command.Remote,
		fence, strconv.FormatInt(start, 10), strconv.FormatInt(end, 10), digest)})
	if err != nil {
		return ErrInvalid
	}
	var out MediaReceipt
	_, err = c.request(ctx, http.MethodPost, "/artexseo/v3/media", nil, envelope, &out)
	if err == nil && !out.BoundTo(command, raw) {
		return ErrConflict
	}
	return err
}

func (c Connector) LookupMedia(ctx context.Context, id string) (MediaReceipt, error) {
	var out MediaReceipt
	if !ValidID(id) {
		return out, ErrInvalid
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v3/media/"+id,
		url.Values{"_artex_readback": {uuid.NewString()}}, nil, &out)
	if err == nil && (out.Contract != MediaContract || out.Site != c.site || out.ID != id) {
		err = ErrIdentity
	}
	return out, err
}

// VerifyImportedMedia compares the receipt with the native REST attachment,
// including derived sizes, then downloads and hashes the original bytes.
func (c Connector) VerifyImportedMedia(ctx context.Context, receipt MediaReceipt) error {
	if receipt.State != "complete" || receipt.Site != c.site || receipt.AttachmentID < 1 ||
		!c.validImportedMediaURL(receipt.URL) || receipt.Size < 1 || receipt.Size > MaxMediaBytes {
		return ErrInvalid
	}
	var object struct {
		ID      int64  `json:"id"`
		Author  int64  `json:"author"`
		Alt     string `json:"alt_text"`
		Type    string `json:"media_type"`
		MIME    string `json:"mime_type"`
		URL     string `json:"source_url"`
		Details struct {
			Width  int                  `json:"width"`
			Height int                  `json:"height"`
			Sizes  map[string]MediaSize `json:"sizes"`
		} `json:"media_details"`
	}
	query := url.Values{"_fields": {"id,author,alt_text,media_type,mime_type,source_url,media_details"},
		"_artex_readback": {uuid.NewString()}}
	_, err := c.request(ctx, http.MethodGet, "/wp/v2/media/"+strconv.FormatInt(receipt.AttachmentID, 10), query, nil, &object)
	if err != nil {
		return err
	}
	// WordPress includes the original file as the synthetic full size.
	delete(object.Details.Sizes, "full")
	if object.ID != receipt.AttachmentID || object.Author != receipt.Author || object.Alt != receipt.Alt ||
		object.Type != "image" || object.MIME != "image/webp" || object.URL != receipt.URL ||
		object.Details.Width != receipt.Width || object.Details.Height != receipt.Height ||
		!maps.Equal(object.Details.Sizes, receipt.Sizes) {
		return ErrConflict
	}
	for _, size := range receipt.Sizes {
		if size.Width < 1 || size.Height < 1 || !c.validImportedMediaURL(size.URL) {
			return ErrConflict
		}
	}
	res, body, err := c.publicGet(ctx, receipt.URL)
	if err != nil {
		return err
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != http.StatusOK || res.Request.URL.String() != receipt.URL || kind != "image/webp" ||
		len(body) != receipt.Size || Hash(body) != receipt.SHA256 {
		return ErrConflict
	}
	return nil
}

func (c Connector) validImportedMediaURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && c.releasePublicURL(u) && strings.HasSuffix(u.Path, ".webp")
}
