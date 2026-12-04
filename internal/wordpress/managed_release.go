package wordpress

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	ManagedPublishContract    = "WordPressPublish@3"
	ManagedBodyContract       = "WordPressBody@3"
	ManagedBodyRepairContract = "WordPressBody@4"
)

func IsManagedBodyContract(contract string) bool {
	return contract == ManagedBodyContract || contract == ManagedBodyRepairContract
}

type ManagedUpdateRule struct {
	Kind       string   `json:"object_type"`
	Prefix     string   `json:"prefix"`
	Fields     []string `json:"fields"`
	StaticHome bool     `json:"static_home,omitempty"`
}

func validManagedKind(kind string) bool { return kind == "post" || kind == "page" }

func ValidManagedReleasePath(kind, path string) bool {
	return validManagedKind(kind) && (ValidReleasePath(path) || kind == "page" && path == "/")
}

func (r ManagedUpdateRule) valid() bool {
	return validManagedKind(r.Kind) && strings.HasSuffix(r.Prefix, "/") && len(r.Prefix) <= 159 &&
		(r.Prefix == "/" || ValidReleasePath(r.Prefix)) &&
		(!r.StaticHome || r.Kind == "page" && r.Prefix == "/") &&
		(slices.Equal(r.Fields, []string{"title"}) || slices.Equal(r.Fields, []string{"content"}) ||
			slices.Equal(r.Fields, []string{"content", "title"}))
}

func (i ReleaseIdentity) AllowsManagedUpdate(kind, path string, titleChanged, bodyChanged bool) bool {
	return i.ManagedUpdate == ManagedPublishContract && ValidManagedReleasePath(kind, path) && slices.ContainsFunc(i.ManagedRules, func(rule ManagedUpdateRule) bool {
		matches := rule.StaticHome && path == "/" || !rule.StaticHome && strings.HasPrefix(path, rule.Prefix) && len(path) > len(rule.Prefix)
		return rule.valid() && rule.Kind == kind && matches &&
			(!titleChanged || slices.Contains(rule.Fields, "title")) && (!bodyChanged || slices.Contains(rule.Fields, "content"))
	})
}

func (i ReleaseIdentity) managedProof() ([]string, bool) {
	var proof []string
	if i.Inventory != "" {
		if i.Inventory != InventoryContract {
			return nil, false
		}
		proof = append(proof, i.Inventory)
	}
	if i.ManagedUpdate == "" && len(i.ManagedRules) == 0 {
		return proof, i.ManagedBodyRepair == ""
	}
	if i.ManagedUpdate != ManagedPublishContract || len(i.ManagedRules) == 0 || len(i.ManagedRules) > 32 ||
		!slices.Contains(i.Actions, UpdateReleased) {
		return nil, false
	}
	rules := make([]string, 0, len(i.ManagedRules))
	for _, rule := range i.ManagedRules {
		encoded := rule.Kind + "|" + rule.Prefix + "|" + strings.Join(rule.Fields, ":")
		if rule.StaticHome {
			encoded += "|static-home"
		}
		if !rule.valid() || slices.Contains(rules, encoded) {
			return nil, false
		}
		rules = append(rules, encoded)
	}
	proof = append(proof, ManagedPublishContract, ManagedBodyContract, strings.Join(rules, ","))
	if i.ManagedBodyRepair == ManagedBodyRepairContract {
		return append(proof, i.ManagedBodyRepair), true
	}
	return proof, i.ManagedBodyRepair == ""
}

// ReadManagedReleaseObject verifies the typed raw object via a signed Bridge
// response and its identity, path, status, author and thumbnail through core REST.
func (c Connector) ReadManagedReleaseObject(ctx context.Context, id ReleaseIdentity, kind string, objectID int64, path string) (ReleaseObject, error) {
	return c.readManagedReleaseObject(ctx, id, kind, objectID, path, false)
}

func (c Connector) ReadSEOManagedReleaseObject(ctx context.Context, id ReleaseIdentity, kind string, objectID int64, path string) (ReleaseObject, error) {
	return c.readManagedReleaseObject(ctx, id, kind, objectID, path, true)
}

func (c Connector) readManagedReleaseObject(ctx context.Context, id ReleaseIdentity, kind string, objectID int64, path string, seo bool) (ReleaseObject, error) {
	var out ReleaseObject
	if id.Site != c.site || id.Origin != c.origin || !ValidID(id.Remote) || !ValidHash(id.Revision) ||
		objectID <= 0 || !ValidManagedReleasePath(kind, path) ||
		id.Inventory != InventoryContract && !id.AllowsManagedUpdate(kind, path, false, false) {
		return out, ErrInvalid
	}
	object := strconv.FormatInt(objectID, 10)
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	contract := ManagedPublishContract
	query := url.Values{"challenge": {nonce}, "expires_ms": {until}, "kind": {kind}, "path": {path}}
	if seo {
		contract = SEOPublishContract
		query.Set("seo_metadata", "1")
	}
	query.Set("proof", signature(c.key, contract, "read", nonce, until, id.Site, id.Remote, id.Revision, kind, object, path))
	var response struct {
		Payload string `json:"payload"`
		Proof   string `json:"proof"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/artexseo/v3/managed-objects/"+object, query, nil, &response); err != nil {
		return out, err
	}
	expected := signature(c.key, contract, "object", nonce, id.Site, id.Remote, id.Revision, Hash([]byte(response.Payload)))
	if !hmac.Equal([]byte(expected), []byte(response.Proof)) || json.Unmarshal([]byte(response.Payload), &out) != nil ||
		out.ID != objectID || out.Kind != kind || out.Author < 0 || out.Fields.Status != "publish" || !ValidHash(out.Version) ||
		seo != out.Fields.HasSEO() || seo && (!out.Fields.ValidSEO() || !id.SupportsSEO(out.Fields.SEOAdapter, out.Fields.SEOAdapterVersion)) ||
		out.Fields.FeaturedMedia == nil || *out.Fields.FeaturedMedia < 0 || !c.MatchesPath(out.URL, path) {
		return ReleaseObject{}, ErrIdentity
	}
	var core Object
	q := url.Values{"_fields": {"id,type,status,author,link,featured_media"}, "_artex_readback": {uuid.NewString()}}
	if _, err := c.request(ctx, http.MethodGet, "/wp/v2/"+kinds[kind]+"/"+object, q, nil, &core); err != nil {
		return out, err
	}
	if core.ID != objectID || core.Author != out.Author || core.Type != kind || core.Status != "publish" || core.Link != out.URL ||
		core.FeaturedMedia == nil || *core.FeaturedMedia != *out.Fields.FeaturedMedia {
		return out, ErrConflict
	}
	return out, nil
}
