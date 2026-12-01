// Package wordpress implements the site-bound ARTEXSEO Bridge wire protocols.
package wordpress

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	Protocol = "artexseo-bridge/2"
	Contract = "WordPressWrite@2"
	MaxField = 120000
	maxBody  = 2 << 20
)

var (
	ErrInvalid     = errors.New("invalid WordPress Bridge request")
	ErrIdentity    = errors.New("WordPress installation identity or capability revision changed")
	ErrAuth        = errors.New("WordPress credential or execution permission denied")
	ErrUnsupported = errors.New("WordPress Bridge capability is unsupported")
	ErrRemote      = errors.New("WordPress Bridge response unavailable")
	ErrRedirect    = errors.New("WordPress redirects are refused")
	ErrConflict    = errors.New("WordPress target or request conflicts with the approved version")
	ErrAbsent      = errors.New("WordPress object or execution receipt is absent")
)

func ValidID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func Hash(raw []byte) string {
	value := sha256.Sum256(raw)
	return hex.EncodeToString(value[:])
}

func Digest(value any) string {
	raw, _ := json.Marshal(value)
	return Hash(raw)
}

func ValidHash(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && value == strings.ToLower(value)
}

// FieldsHash is shared with PHP and covers exact UTF-8 field bytes.
func FieldsHash(fields map[string]string) string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var canonical strings.Builder
	for _, key := range keys {
		canonical.WriteString(key + "\x00" + Hash([]byte(fields[key])) + "\n")
	}
	return Hash([]byte(canonical.String()))
}

func signature(key []byte, fields ...string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join(fields, "\n")))
	return hex.EncodeToString(mac.Sum(nil))
}

type Credential struct {
	Login    string `json:"login"`
	Password string `json:"application_password"`
	Signing  string `json:"bridge_key"`
}

func (c Credential) signingKey() ([]byte, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(c.Signing)
	if err != nil || len(key) != sha256.Size || base64.StdEncoding.EncodeToString(key) != c.Signing ||
		c.Login == "" || len(c.Login) > 100 || strings.ContainsAny(c.Login, ":\r\n\x00") ||
		len(c.Password) < 20 || len(c.Password) > 100 || strings.ContainsAny(c.Password, "\r\n\x00") {
		return nil, ErrInvalid
	}
	return key, nil
}

type Identity struct {
	Site          string `json:"site_id"`
	Origin        string `json:"origin"`
	RemoteID      string `json:"remote_site_identity"`
	WPVersion     string `json:"wp_version"`
	BridgeVersion string `json:"bridge_version"`
	UserID        int64  `json:"user_id"`
	Protocol      string `json:"protocol"`
	Revision      string `json:"capability_version"`
	Ready         bool   `json:"conditional_update"`
	Revisions     bool   `json:"revisions"`
	MediaAlt      bool   `json:"media_alt"`
	PageDrafts    bool   `json:"page_draft_updates"`
	Authenticated bool   `json:"authenticated"`
}

type Profile struct {
	Identity     Identity        `json:"identity"`
	Capabilities map[string]bool `json:"capabilities"`
}

type LinkTarget struct {
	ID      int64  `json:"remote_object_id"`
	Kind    string `json:"remote_object_type"`
	Version string `json:"remote_version"`
}

type Change struct {
	Before  map[string]string `json:"before"`
	After   map[string]string `json:"after"`
	Targets []LinkTarget      `json:"link_targets,omitempty"`
}

type Action struct {
	ExecutionID     string `json:"execution_id"`
	ApprovalID      string `json:"approval_id"`
	ApprovalVersion int    `json:"approval_version"`
	ActionID        string `json:"action_id"`
	Site            string `json:"site_id"`
	Remote          string `json:"remote_site_identity"`
	Kind            string `json:"remote_object_type"`
	ObjectID        int64  `json:"remote_object_id"`
	BeforeHash      string `json:"expected_before_hash"`
	AfterHash       string `json:"approved_after_hash"`
	Version         string `json:"expected_remote_version"`
	PayloadHash     string `json:"payload_hash"`
	Key             string `json:"idempotency_key"`
	Type            string `json:"action_type"`
	Payload         string `json:"payload"`
}

func (a *Action) SetChange(change Change) {
	raw, _ := json.Marshal(change)
	a.Payload = string(raw)
	a.PayloadHash = Hash(raw)
	a.BeforeHash = FieldsHash(change.Before)
	a.AfterHash = FieldsHash(change.After)
}

func (a Action) Change() (Change, error) {
	var change Change
	if len(a.Payload) > maxBody || Hash([]byte(a.Payload)) != a.PayloadHash ||
		json.Unmarshal([]byte(a.Payload), &change) != nil ||
		a.BeforeHash != FieldsHash(change.Before) || a.AfterHash != FieldsHash(change.After) {
		return change, ErrInvalid
	}
	return change, nil
}

type Command struct {
	Contract      string   `json:"contract_version"`
	Actions       []Action `json:"actions"`
	Parent        string   `json:"restore_of,omitempty"`
	ParentID      int64    `json:"remote_parent"`
	ParentVersion string   `json:"remote_parent_version"`
}

type ActionReceipt struct {
	ID      string `json:"action_id"`
	Key     string `json:"idempotency_key"`
	Payload string `json:"payload_hash"`
	Before  string `json:"before_hash"`
	After   string `json:"after_hash"`
}

type Receipt struct {
	Contract        string          `json:"contract_version"`
	ID              string          `json:"execution_id"`
	Site            string          `json:"site_id"`
	Remote          string          `json:"remote_site_identity"`
	ApprovalID      string          `json:"approval_id"`
	ApprovalVersion int             `json:"approval_version"`
	Fence           int             `json:"fencing_token"`
	Payload         string          `json:"payload_hash"`
	Kind            string          `json:"remote_object_type"`
	ObjectID        int64           `json:"remote_object_id"`
	Revision        int64           `json:"remote_revision_id"`
	BeforeVersion   string          `json:"before_version"`
	AfterVersion    string          `json:"after_version"`
	Actions         []ActionReceipt `json:"actions"`
	Parent          string          `json:"restore_of,omitempty"`
}

func (r Receipt) Matches(command Command, fence int) bool {
	if len(command.Actions) == 0 {
		return false
	}
	a := command.Actions[0]
	if r.Contract != Contract || r.ID != a.ExecutionID || r.Site != a.Site || r.Remote != a.Remote ||
		r.ApprovalID != a.ApprovalID || r.ApprovalVersion != a.ApprovalVersion || r.Fence != fence ||
		r.Payload != Digest(command) || r.Kind != a.Kind || r.ObjectID < 1 || (a.ObjectID > 0 && r.ObjectID != a.ObjectID) ||
		r.BeforeVersion != a.Version || !ValidHash(r.AfterVersion) || r.Parent != command.Parent ||
		len(r.Actions) != len(command.Actions) {
		return false
	}
	for i, action := range command.Actions {
		if r.Actions[i] != (ActionReceipt{action.ActionID, action.Key, action.PayloadHash, action.BeforeHash, action.AfterHash}) {
			return false
		}
	}
	return true
}

// Send is used by the execution engine after its durable, fenced claim.
func (c Connector) Send(ctx context.Context, command Command, fence int, issued, expires time.Time) (int, error) {
	raw, err := json.Marshal(command)
	if err != nil || len(command.Actions) == 0 {
		return 0, ErrInvalid
	}
	id := command.Actions[0].ExecutionID
	start, end := issued.UnixMilli(), expires.UnixMilli()
	envelope, err := json.Marshal(struct {
		ID      string `json:"execution_id"`
		Fence   int    `json:"fencing_token"`
		Issued  int64  `json:"issued_ms"`
		Expires int64  `json:"expires_ms"`
		Hash    string `json:"payload_sha256"`
		Plan    string `json:"plan"`
		MAC     string `json:"signature"`
	}{id, fence, start, end, Hash(raw), string(raw), signature(c.key, Contract, id, strconv.Itoa(fence),
		strconv.FormatInt(start, 10), strconv.FormatInt(end, 10), Hash(raw))})
	if err != nil {
		return 0, ErrInvalid
	}
	var untrusted Receipt
	return c.request(ctx, http.MethodPost, "/artexseo/v2/executions", nil, envelope, &untrusted)
}

func (c Connector) Lookup(ctx context.Context, id string) (Receipt, error) {
	var out Receipt
	if !ValidID(id) {
		return out, ErrInvalid
	}
	_, err := c.request(ctx, http.MethodGet, "/artexseo/v2/executions/"+id, url.Values{"_artex_readback": {uuid.NewString()}}, nil, &out)
	return out, err
}
