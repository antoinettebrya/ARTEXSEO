package wordpress

import (
	"context"
	"crypto/hmac"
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
	if !validTemplateSource(observed) || observed.Adapter != TemplateBlockAdapter || !ValidHash(observed.EffectiveHash) {
		return BlockTemplateSource{}, ErrInvalid
	}
	return c.readBlockTemplateSource(ctx, identity, BlockTemplateSource{Kind: observed.Kind, BlockID: observed.BlockID,
		PostID: observed.PostID, Origin: observed.Origin, RawHash: observed.Hash, EffectiveHash: observed.EffectiveHash,
		Version: observed.Revision})
}

// ReadBlockTemplatePostcondition binds the current native object to a signed
// deployment result, without asking WordPress to render any affected route.
// The exact native revision already incorporates WordPress's effective hash.
func (c Connector) ReadBlockTemplatePostcondition(ctx context.Context, identity ReleaseIdentity,
	command TemplateDeployment, receipt TemplateDeploymentReceipt, original BlockTemplateSource) (BlockTemplateSource, error) {
	var patch, target BlockTemplatePatch
	if !receipt.Matches(command) || command.Adapter != TemplateBlockAdapter ||
		command.Site != identity.Site || command.Remote != identity.Remote || command.Capability != identity.Revision ||
		command.Theme != original.Theme || command.ThemeVersion != original.ThemeVersion ||
		json.Unmarshal([]byte(command.Patch), &patch) != nil || json.Unmarshal(receipt.Target, &target) != nil ||
		target.BlockID != original.BlockID || target.Kind != original.Kind || target.PostID <= 0 ||
		target.BlockID != patch.BlockID || target.Kind != patch.Kind ||
		(patch.PostID != 0 && patch.PostID != target.PostID) || (original.PostID > 0 && original.PostID != target.PostID) ||
		(command.Parent != "" && patch.PostID == 0) {
		return BlockTemplateSource{}, ErrConflict
	}
	expect := BlockTemplateSource{Kind: target.Kind, BlockID: target.BlockID, PostID: target.PostID,
		Origin: "database", Theme: command.Theme, ThemeVersion: command.ThemeVersion,
		RawHash: receipt.AfterState, Version: receipt.AfterVersion}
	if command.Parent != "" && original.PostID == 0 {
		expect.Origin, expect.PostID = "theme_file", 0
	}
	return c.readBlockTemplateSource(ctx, identity, expect)
}

func (c Connector) readBlockTemplateSource(ctx context.Context, identity ReleaseIdentity, expect BlockTemplateSource) (BlockTemplateSource, error) {
	var out BlockTemplateSource
	theme, slug, hasID := strings.Cut(expect.BlockID, "//")
	if identity.Site != c.site || identity.Origin != c.origin || !ValidID(identity.Remote) || !ValidHash(identity.Revision) ||
		identity.TemplateDiscovery != TemplateDiscoveryContract || !ValidHash(identity.TemplateDeployRevision) ||
		!slices.Contains(identity.TemplateAdapters, TemplateBlockAdapter) || expect.PostID < 0 ||
		(expect.Kind != "wp_template" && expect.Kind != "wp_template_part") || !ValidHash(expect.RawHash) || !ValidHash(expect.Version) ||
		(expect.Origin != "database" && expect.Origin != "theme_file") || (expect.PostID == 0) != (expect.Origin == "theme_file") ||
		!hasID || theme == "" || slug == "" || strings.ContainsAny(theme+slug, "/\\\x00\r\n") {
		return out, ErrInvalid
	}
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	postID := strconv.FormatInt(expect.PostID, 10)
	mode := "request"
	if expect.EffectiveHash == "" {
		mode = "postcondition"
	}
	proof := signature(c.key, BlockTemplateSourceContract, mode, nonce, until, identity.Site, identity.Remote, identity.Revision,
		expect.Kind, expect.BlockID, postID, expect.RawHash, expect.EffectiveHash, expect.Version)
	q := url.Values{"challenge": {nonce}, "expires_ms": {until}, "proof": {proof}, "kind": {expect.Kind}, "block_id": {expect.BlockID},
		"post_id": {postID}, "source_sha256": {expect.RawHash}, "effective_sha256": {expect.EffectiveHash}, "source_revision": {expect.Version}}
	if mode == "postcondition" {
		q.Set("mode", mode)
	}
	var signed struct {
		Payload string `json:"payload"`
		Proof   string `json:"proof"`
	}
	var rejection string
	if _, err := c.requestWithRejection(ctx, http.MethodGet, "/artexseo/v3/block-template-source", q, nil, &signed, &rejection); err != nil {
		// Earlier Bridge versions authorize the original route-bound request.
		if mode == "postcondition" && errors.Is(err, ErrAuth) && rejection == "artexseo_block_template_source_permit" {
			return out, ErrUnsupported
		}
		return out, err
	}
	expected := signature(c.key, BlockTemplateSourceContract, "response", nonce, identity.Site, identity.Remote, identity.Revision, Hash([]byte(signed.Payload)))
	if !hmac.Equal([]byte(expected), []byte(signed.Proof)) || json.Unmarshal([]byte(signed.Payload), &out) != nil ||
		out.Contract != BlockTemplateSourceContract || out.Theme != theme || len(out.ThemeVersion) > 128 ||
		out.Kind != expect.Kind || out.BlockID != expect.BlockID || out.PostID != expect.PostID || out.Origin != expect.Origin ||
		out.RawHash != expect.RawHash || !ValidHash(out.EffectiveHash) || (expect.EffectiveHash != "" && out.EffectiveHash != expect.EffectiveHash) ||
		out.Version != expect.Version ||
		out.Value == "" || len(out.Value) > MaxField || Hash([]byte(out.Value)) != out.RawHash {
		return BlockTemplateSource{}, ErrIdentity
	}
	if expect.ThemeVersion != "" && out.ThemeVersion != expect.ThemeVersion {
		return BlockTemplateSource{}, ErrConflict
	}
	if out.ThemeVersion == "" {
		return BlockTemplateSource{}, ErrUnsupported
	}
	return out, nil
}
