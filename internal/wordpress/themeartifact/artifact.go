package themeartifact

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
)

const Contract = "WordPressThemeArtifact@1"

var (
	ErrScope    = errors.New("theme artifact exceeds authorized scope")
	ErrIdentity = errors.New("theme artifact has invalid identity or evidence")
	ErrConflict = errors.New("theme files no longer match the verified source version")
	ErrAbsent   = errors.New("theme deployment receipt absent")
)

const (
	maxChanges   = 24
	maxFileBytes = 192 << 10
	maxBodyBytes = 1024 << 10
	maxFiles     = 2048
)

const (
	ClassicAdapter          = "classic_theme_files@1"
	ClassicDirectoryAdapter = "classic_theme_files@2"
	ClassicBatchedAdapter   = "classic_theme_files@3"
)

var siteID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var slug = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
var opaqueID = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,96}$`)
var logicalPath = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*$`)

type File struct {
	Path string `json:"path"`
	Hash string `json:"sha256"`
}

type Change struct {
	Path   string `json:"path"`
	Before string `json:"source_sha256"`
	After  string `json:"target_sha256"`
	Data   []byte `json:"data"`
}

type Check struct {
	Route  string `json:"route"`
	Source string `json:"actual_template_sha256"`
	At1440 string `json:"desktop_render_sha256"`
	At412  string `json:"mobile_render_sha256"`
}

type Evidence struct {
	CodeRole      string                  `json:"implementation_model_snapshot"`
	ReviewRole    string                  `json:"code_review_model_snapshot"`
	VisualRole    string                  `json:"visual_review_model_snapshot"`
	CodeReview    string                  `json:"code_review_evidence_sha256"`
	VisualReview  string                  `json:"visual_review_evidence_sha256"`
	StaticCheck   string                  `json:"static_validation_sha256"`
	NativeVersion string                  `json:"wordpress_version"`
	Checks        []Check                 `json:"routes"`
	BatchEvidence *templateproof.Coverage `json:"batch_evidence,omitempty"`
}

type Artifact struct {
	Version          string    `json:"contract_version"`
	ID               string    `json:"operation_id"`
	Site             string    `json:"site_id"`
	Task             string    `json:"task_id"`
	Theme            string    `json:"stylesheet"`
	Adapter          string    `json:"adapter_version"`
	PolicyRevision   int       `json:"policy_revision"`
	Source           string    `json:"source_manifest_sha256"`
	Target           string    `json:"target_manifest_sha256"`
	TemplateEvidence string    `json:"source_evidence_sha256"`
	Issued           time.Time `json:"issued_at"`
	Expires          time.Time `json:"expires_at"`
	Changes          []Change  `json:"changes"`
	Evidence         Evidence  `json:"evidence"`
}

type Policy struct {
	Site     string   `json:"site_id"`
	Theme    string   `json:"stylesheet"`
	Revision int      `json:"revision"`
	Routes   []string `json:"routes"`
	Files    []string `json:"files"`
}

func Digest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func validDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size && strings.ToLower(value) == value
}

func validPath(name string) bool {
	if len(name) > 240 || !logicalPath.MatchString(name) || !utf8.ValidString(name) {
		return false
	}
	parts := strings.Split(name, "/")
	for _, part := range parts {
		lower := strings.ToLower(part)
		if strings.Contains(part, "..") || strings.HasSuffix(part, ".") ||
			strings.HasPrefix(lower, "wp-config") || lower == "vendor" || lower == "node_modules" ||
			strings.Contains(lower, "secret") || strings.Contains(lower, "credential") {
			return false
		}
	}
	return true
}

func validChangePath(name string) bool {
	return validPath(name) && slices.Contains([]string{".php", ".html", ".css", ".js", ".json"}, strings.ToLower(path.Ext(name)))
}

func validRoute(route string) bool {
	return strings.HasPrefix(route, "/") && len(route) <= 512 && utf8.ValidString(route) &&
		!strings.HasPrefix(route, "//") && !strings.ContainsAny(route, "?%#\\") &&
		!strings.ContainsFunc(route, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) &&
		(route == "/" || strings.TrimSuffix(route, "/") == path.Clean(route))
}

func Manifest(files []File) (string, error) {
	if len(files) == 0 || len(files) > maxFiles {
		return "", ErrScope
	}
	ordered := slices.Clone(files)
	slices.SortFunc(ordered, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	for i, file := range ordered {
		if !validPath(file.Path) || !validDigest(file.Hash) || i > 0 && ordered[i-1].Path == file.Path {
			return "", ErrScope
		}
	}
	raw, err := json.Marshal(ordered)
	if err != nil {
		return "", err
	}
	return Digest(raw), nil
}

func (a Artifact) Validate(p Policy, now time.Time) error {
	if a.Version != Contract || !opaqueID.MatchString(a.ID) || !opaqueID.MatchString(a.Task) ||
		!siteID.MatchString(a.Site) || !slug.MatchString(a.Theme) || a.Site != p.Site || a.Theme != p.Theme ||
		a.PolicyRevision <= 0 || a.PolicyRevision != p.Revision ||
		!validDigest(a.Source) || !validDigest(a.Target) || a.Source == a.Target ||
		!validDigest(a.TemplateEvidence) || a.Issued.IsZero() || a.Issued.After(now.Add(time.Second)) ||
		!now.Before(a.Expires) || a.Expires.Sub(a.Issued) > 15*time.Minute || !a.Expires.After(a.Issued) {
		return ErrIdentity
	}
	e := a.Evidence
	routeCount := len(e.Checks)
	if (a.Adapter == ClassicBatchedAdapter) != (e.BatchEvidence != nil) {
		return ErrIdentity
	}
	var routeCountOK bool
	switch a.Adapter {
	case ClassicAdapter:
		routeCountOK = routeCount <= templateproof.MaxRoutes && routeCount == len(p.Routes)
	case ClassicDirectoryAdapter, ClassicBatchedAdapter:
		// The signed manifest digest scopes the exact affected routes. The
		// worker still intersects every route and file with the operator ACL.
		limit := templateproof.BatchSize
		if a.Adapter == ClassicBatchedAdapter {
			limit = templateproof.MaxRoutes
			if e.BatchEvidence.Contract == templateproof.LargeContract {
				limit = e.BatchEvidence.RouteLimit
			}
		}
		routeCountOK = routeCount > 0 && routeCount <= limit && routeCount <= len(p.Routes)
	default:
		return ErrIdentity
	}
	if len(a.Changes) == 0 || len(a.Changes) > maxChanges || len(p.Routes) == 0 || len(p.Routes) > templateproof.MaxCapacityRoutes || !routeCountOK {
		return ErrScope
	}
	previous, size := "", 0
	for _, patch := range a.Changes {
		size += len(patch.Data)
		if patch.Path <= previous || !validChangePath(patch.Path) || !slices.Contains(p.Files, patch.Path) ||
			!validDigest(patch.Before) || patch.Before == patch.After || patch.After != Digest(patch.Data) ||
			len(patch.Data) == 0 || len(patch.Data) > maxFileBytes || size > maxBodyBytes ||
			!utf8.Valid(patch.Data) || strings.IndexByte(string(patch.Data), 0) >= 0 {
			return ErrScope
		}
		previous = patch.Path
	}
	if !validDigest(e.CodeRole) || !validDigest(e.ReviewRole) || !validDigest(e.VisualRole) ||
		e.CodeRole == e.ReviewRole || e.CodeRole == e.VisualRole ||
		!validDigest(e.CodeReview) || !validDigest(e.VisualReview) || !validDigest(e.StaticCheck) || e.NativeVersion == "" {
		return ErrIdentity
	}
	allowedRoutes := make(map[string]struct{}, len(p.Routes))
	for _, route := range p.Routes {
		allowedRoutes[route] = struct{}{}
	}
	routes := make([]string, 0, routeCount)
	for i, check := range e.Checks {
		_, allowed := allowedRoutes[check.Route]
		if !allowed {
			return ErrScope
		}
		if !validRoute(check.Route) || i > 0 && check.Route <= e.Checks[i-1].Route ||
			!validDigest(check.Source) || !validDigest(check.At1440) || !validDigest(check.At412) {
			return ErrIdentity
		}
		routes = append(routes, check.Route)
	}
	if e.BatchEvidence != nil && (!e.BatchEvidence.Valid(routes, a.TemplateEvidence) || e.BatchEvidence.ValidUntilMS < a.Expires.UnixMilli()) {
		return ErrIdentity
	}
	return nil
}

func (a Artifact) Authorize(policy Policy, key []byte, now time.Time, signature string) error {
	if err := a.Validate(policy, now); err != nil {
		return err
	}
	if len(key) != 32 || !validDigest(signature) {
		return ErrIdentity
	}
	proof, err := hex.DecodeString(signature)
	if err != nil {
		return ErrIdentity
	}
	authenticated, err := a.authenticatedDigest(key)
	if err != nil {
		return err
	}
	if !hmac.Equal(proof, authenticated) {
		return ErrIdentity
	}
	return nil
}

// Sign binds the exact reviewed artifact to an isolated deployment scope.
func (a Artifact) Sign(policy Policy, key []byte, now time.Time) (string, error) {
	if err := a.Validate(policy, now); err != nil {
		return "", err
	}
	if len(key) != 32 {
		return "", ErrIdentity
	}
	digest, err := a.authenticatedDigest(key)
	return hex.EncodeToString(digest), err
}

func (a Artifact) authenticatedDigest(key []byte) ([]byte, error) {
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(Contract + "\x00"))
	mac.Write(raw)
	return mac.Sum(nil), nil
}
