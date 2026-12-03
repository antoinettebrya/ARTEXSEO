package wordpress

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/google/uuid"
)

const TemplateDiscoveryContract = "WordPressTemplateSources@1"

type TemplateEvidence struct {
	Contract      string           `json:"contract_version"`
	Path          string           `json:"path"`
	URL           string           `json:"url"`
	Context       string           `json:"context"`
	Status        string           `json:"status"`
	Reason        string           `json:"reason,omitempty"`
	Theme         string           `json:"theme"`
	ThemeVersion  string           `json:"theme_version"`
	ParentTheme   string           `json:"parent_theme"`
	ParentVersion string           `json:"parent_version,omitempty"`
	ObjectType    string           `json:"object_type,omitempty"`
	ObjectID      int64            `json:"object_id,omitempty"`
	Source        TemplateSource   `json:"source"`
	Parts         []TemplateSource `json:"parts"`
	Builder       *TemplateBuilder `json:"builder,omitempty"`
	Digest        string           `json:"digest"`
	ObservedAt    time.Time        `json:"observed_at"`
}

type TemplateSource struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	Role             string `json:"role"`
	Origin           string `json:"origin"`
	Theme            string `json:"theme,omitempty"`
	RelativePath     string `json:"relative_path,omitempty"`
	Hash             string `json:"sha256"`
	EffectiveHash    string `json:"effective_sha256,omitempty"`
	Revision         string `json:"revision"`
	PostID           int64  `json:"post_id,omitempty"`
	TermID           int64  `json:"term_id,omitempty"`
	NativeRevisionID int64  `json:"native_revision_id,omitempty"`
	ModifiedGMT      string `json:"modified_gmt,omitempty"`
	BlockID          string `json:"block_id,omitempty"`
	Adapter          string `json:"adapter"`
}

type TemplateBuilder struct {
	Type         string                `json:"type"`
	Version      string                `json:"version,omitempty"`
	DocumentType string                `json:"document_type,omitempty"`
	DataVersion  string                `json:"data_version,omitempty"`
	Hash         string                `json:"sha256,omitempty"`
	Status       string                `json:"status"`
	Nodes        []TemplateBuilderNode `json:"nodes,omitempty"`
}

// Builder nodes describe the editor structure and retain the settings digest
// without returning private settings or rendered content to the catalog.
type TemplateBuilderNode struct {
	ID       string `json:"id"`
	Parent   string `json:"parent,omitempty"`
	Kind     string `json:"kind"`
	Widget   string `json:"widget,omitempty"`
	Settings string `json:"settings_sha256"`
}

func (i ReleaseIdentity) templateProof() ([]string, bool) {
	if i.TemplateDiscovery == "" && i.TemplateRevision == "" {
		return nil, len(i.TemplateAdapters) == 0 && i.TemplateDeployRevision == "" && i.TemplateBatchEvidence == "" && i.TemplateBatchRouteLimit == 0
	}
	if i.TemplateDiscovery != TemplateDiscoveryContract || !ValidHash(i.TemplateRevision) {
		return nil, false
	}
	proof := []string{i.TemplateDiscovery, i.TemplateRevision}
	if len(i.TemplateAdapters) == 0 {
		return proof, i.TemplateDeployRevision == "" && i.TemplateBatchEvidence == "" && i.TemplateBatchRouteLimit == 0
	}
	if len(i.TemplateAdapters) > 2 || !ValidHash(i.TemplateDeployRevision) {
		return nil, false
	}
	for index, adapter := range i.TemplateAdapters {
		if !validTemplateDeploymentAdapter(adapter) || slices.Contains(i.TemplateAdapters[:index], adapter) {
			return nil, false
		}
	}
	proof = append(proof, TemplateDeploymentContract, i.TemplateDeployRevision, strings.Join(i.TemplateAdapters, ","))
	switch i.TemplateBatchEvidence {
	case "":
		return proof, i.TemplateBatchRouteLimit == 0
	case templateproof.Contract:
		return append(proof, templateproof.Contract), i.TemplateBatchRouteLimit == 0
	case templateproof.LargeContract:
		if i.TemplateBatchRouteLimit <= templateproof.MaxRoutes || i.TemplateBatchRouteLimit > templateproof.MaxCapacityRoutes {
			return nil, false
		}
		return append(proof, templateproof.LargeContract, strconv.Itoa(i.TemplateBatchRouteLimit)), true
	default:
		return nil, false
	}
}

func (i ReleaseIdentity) SupportsTemplateBatchEvidence(contract string, routeLimit int) bool {
	switch contract {
	case templateproof.Contract:
		return i.TemplateBatchEvidence == templateproof.Contract || i.TemplateBatchEvidence == templateproof.LargeContract
	case templateproof.LargeContract:
		return i.TemplateBatchEvidence == templateproof.LargeContract && routeLimit > templateproof.MaxRoutes && routeLimit <= i.TemplateBatchRouteLimit
	default:
		return false
	}
}

func ValidTemplateProbePath(path string) bool {
	return utf8.ValidString(path) && strings.HasPrefix(path, "/") && len(path) <= 768 && !strings.Contains(path, "//") &&
		!strings.ContainsAny(path, "?#%\\<>") && !strings.ContainsFunc(path, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) &&
		!slices.ContainsFunc(strings.Split(path, "/"), func(part string) bool { return part == "." || part == ".." }) &&
		!slices.Contains([]string{"wp-admin", "wp-json", "wp-includes", "wp-content", "wp-login.php", "xmlrpc.php"}, strings.SplitN(path[1:], "/", 2)[0])
}

func validTemplateSource(source TemplateSource) bool {
	if source.ID == "" || len(source.ID) > 256 || source.Role == "" || len(source.Role) > 64 || source.PostID < 0 || source.TermID < 0 ||
		len(source.BlockID) > 256 || source.Adapter == "" || len(source.Adapter) > 48 ||
		!ValidHash(source.Hash) || !ValidHash(source.Revision) || source.EffectiveHash != "" && !ValidHash(source.EffectiveHash) ||
		source.NativeRevisionID < 0 || strings.HasPrefix(source.RelativePath, "/") ||
		strings.ContainsAny(source.RelativePath, "\\\x00") || slices.Contains(strings.Split(source.RelativePath, "/"), "..") {
		return false
	}
	switch source.Origin {
	case "theme_file":
		return source.Theme != "" && source.RelativePath != "" && source.PostID == 0 && source.TermID == 0
	case "database":
		return (source.PostID > 0 && source.TermID == 0 || source.Kind == "classic_menu" && source.PostID == 0 && source.TermID > 0) && source.RelativePath == ""
	case "core", "plugin":
		return source.Theme == "" && source.RelativePath != "" && source.PostID == 0 && source.TermID == 0
	case "runtime":
		return source.RelativePath == "" && source.PostID == 0 && source.TermID == 0
	default:
		return false
	}
}

// DiscoverActiveTemplate uses a fresh signed request to the public route with
// no application credentials or cookies. A normal cached page is not template
// evidence. The caller can preserve the prior evidence when proof is unavailable.
func (c Connector) DiscoverActiveTemplate(ctx context.Context, id ReleaseIdentity, path string) (TemplateEvidence, error) {
	var out TemplateEvidence
	if id.Site != c.site || id.Origin != c.origin || !ValidID(id.Remote) || id.TemplateDiscovery != TemplateDiscoveryContract ||
		!ValidHash(id.TemplateRevision) || !ValidTemplateProbePath(path) {
		return out, ErrInvalid
	}
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	query := url.Values{"_artexseo_template_probe": {nonce}}
	pathURL := &url.URL{Path: path, RawQuery: query.Encode()}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+pathURL.String(), nil)
	if err != nil {
		return out, ErrInvalid
	}
	proof := signature(c.key, TemplateDiscoveryContract, "request", nonce, until, id.Site, id.Remote, id.Origin, id.TemplateRevision, path)
	request.Header.Set("X-ArtexSEO-Template-Probe", until+":"+id.TemplateRevision+":"+proof)
	request.Header.Set("Accept", "text/html,application/json")
	request.Header.Set("Cache-Control", "no-store, no-cache, max-age=0")
	response, err := c.client.Do(request)
	if err != nil {
		return out, ErrRemote
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		return out, ErrRedirect
	}
	if response.StatusCode >= 500 || response.StatusCode == http.StatusTooManyRequests {
		return out, ErrRemote
	}
	content, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if content != "application/json" || response.Header.Get("X-ArtexSEO-Template-Proof") != TemplateDiscoveryContract {
		return out, ErrUnsupported
	}
	var signed struct {
		Payload string `json:"payload"`
		Proof   string `json:"proof"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
	if err != nil || len(body) > maxBody || json.Unmarshal(body, &signed) != nil {
		return out, ErrRemote
	}
	expected := signature(c.key, TemplateDiscoveryContract, "response", nonce, id.Site, id.Remote, id.Origin, id.TemplateRevision, Hash([]byte(signed.Payload)))
	if !hmac.Equal([]byte(expected), []byte(signed.Proof)) || json.Unmarshal([]byte(signed.Payload), &out) != nil ||
		out.Contract != TemplateDiscoveryContract || out.Path != path || !c.MatchesPath(out.URL, path) ||
		out.Theme == "" || out.ParentTheme == "" || !ValidHash(out.Digest) || out.ObservedAt.IsZero() || out.ObjectID < 0 || len(out.Parts) > 64 ||
		!slices.Contains([]string{"resolved", "partial", "unsupported"}, out.Status) || out.Status == "resolved" && !validTemplateSource(out.Source) ||
		slices.ContainsFunc(out.Parts, func(source TemplateSource) bool { return !validTemplateSource(source) }) ||
		out.Builder != nil && (len(out.Builder.Nodes) > 256 || out.Builder.Hash != "" && !ValidHash(out.Builder.Hash)) {
		return TemplateEvidence{}, ErrIdentity
	}
	return out, nil
}
