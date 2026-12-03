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

const BlockTemplateSourceContract = "WordPressBlockTemplateSource@1"

type BlockTemplateSource struct {
	Contract      string `json:"contract_version"`
	Kind          string `json:"kind"`
	BlockID       string `json:"block_id"`
	PostID        int64  `json:"post_id"`
	Origin        string `json:"origin"`
	Theme         string `json:"theme"`
	ThemeVersion  string `json:"theme_version"`
	RawHash       string `json:"source_sha256"`
	EffectiveHash string `json:"effective_sha256"`
	Version       string `json:"source_revision"`
	Value         string `json:"value"`
}

// ReadBlockTemplateSource returns the exact scoped WordPress template version
// previously observed at a public route. The endpoint is separate from the
// catalog and is available only to the signed native deployment principal.
func (c Connector) ReadBlockTemplateSource(ctx context.Context, identity ReleaseIdentity, observed TemplateSource) (BlockTemplateSource, error) {
	var out BlockTemplateSource
	theme, slug, hasID := strings.Cut(observed.BlockID, "//")
	if identity.Site != c.site || identity.Origin != c.origin || !ValidID(identity.Remote) || !ValidHash(identity.Revision) ||
		identity.TemplateDiscovery != TemplateDiscoveryContract || !ValidHash(identity.TemplateDeployRevision) ||
		!slices.Contains(identity.TemplateAdapters, TemplateBlockAdapter) || !validTemplateSource(observed) ||
		observed.Adapter != TemplateBlockAdapter || (observed.Kind != "wp_template" && observed.Kind != "wp_template_part") ||
		(observed.Origin != "database" && observed.Origin != "theme_file") || !ValidHash(observed.EffectiveHash) ||
		!hasID || theme == "" || slug == "" || strings.ContainsAny(theme+slug, "/\\\x00\r\n") {
		return out, ErrInvalid
	}
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	postID := strconv.FormatInt(observed.PostID, 10)
	proof := signature(c.key, BlockTemplateSourceContract, "request", nonce, until, identity.Site, identity.Remote, identity.Revision,
		observed.Kind, observed.BlockID, postID, observed.Hash, observed.EffectiveHash, observed.Revision)
	q := url.Values{"challenge": {nonce}, "expires_ms": {until}, "proof": {proof}, "kind": {observed.Kind}, "block_id": {observed.BlockID},
		"post_id": {postID}, "source_sha256": {observed.Hash}, "effective_sha256": {observed.EffectiveHash}, "source_revision": {observed.Revision}}
	var signed struct {
		Payload string `json:"payload"`
		Proof   string `json:"proof"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/artexseo/v3/block-template-source", q, nil, &signed); err != nil {
		return out, err
	}
	expected := signature(c.key, BlockTemplateSourceContract, "response", nonce, identity.Site, identity.Remote, identity.Revision, Hash([]byte(signed.Payload)))
	if !hmac.Equal([]byte(expected), []byte(signed.Proof)) || json.Unmarshal([]byte(signed.Payload), &out) != nil ||
		out.Contract != BlockTemplateSourceContract || out.Theme != theme || len(out.ThemeVersion) > 128 ||
		out.Kind != observed.Kind || out.BlockID != observed.BlockID || out.PostID != observed.PostID || out.Origin != observed.Origin ||
		out.RawHash != observed.Hash || out.EffectiveHash != observed.EffectiveHash || out.Version != observed.Revision ||
		out.Value == "" || len(out.Value) > MaxField || Hash([]byte(out.Value)) != out.RawHash {
		return BlockTemplateSource{}, ErrIdentity
	}
	if out.ThemeVersion == "" {
		return BlockTemplateSource{}, ErrUnsupported
	}
	return out, nil
}
