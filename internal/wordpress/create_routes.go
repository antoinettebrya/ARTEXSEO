package wordpress

import (
	"context"
	"crypto/hmac"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const CreateRoutesContract = "WordPressCreateRoutes@1"

var releaseSegmentPattern = regexp.MustCompile(`^[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?$`)

// CreateRule permits one new post slug beneath a fixed WordPress permalink
// directory. SlugPrefix, when present, requires an additional hyphen-delimited
// prefix on the slug. Rules do not convey update or restore permission.
type CreateRule struct {
	Prefix     string `json:"prefix"`
	SlugPrefix string `json:"slug_prefix,omitempty"`
}

func (r CreateRule) Valid() bool {
	return strings.HasSuffix(r.Prefix, "/") && len(r.Prefix) <= 159 &&
		(r.Prefix == "/" || ValidReleasePath(r.Prefix)) &&
		(r.SlugPrefix == "" || len(r.SlugPrefix) <= 63 && releaseSegmentPattern.MatchString(r.SlugPrefix))
}

func (r CreateRule) matchesTemplate(permalink string) bool {
	return permalink == r.Prefix+"%postname%" || permalink == r.Prefix+"%postname%/"
}

func (r CreateRule) Allows(path, permalink string) bool {
	if !r.Valid() || !ValidReleasePath(path) || !r.matchesTemplate(permalink) {
		return false
	}
	slug, matches := strings.CutPrefix(path, r.Prefix)
	if !matches {
		return false
	}
	if strings.HasSuffix(permalink, "/") {
		slug, matches = strings.CutSuffix(slug, "/")
	}
	return matches && releaseSegmentPattern.MatchString(slug) &&
		(r.SlugPrefix == "" || strings.HasPrefix(slug, r.SlugPrefix+"-"))
}

func (i ReleaseIdentity) AllowsCreate(path string) bool {
	return slices.Contains(i.Actions, StageDraft) && slices.Contains(i.Actions, PublishDraft) &&
		slices.ContainsFunc(i.CreateRules, func(r CreateRule) bool { return r.Allows(path, i.Permalink) })
}

func (i ReleaseIdentity) createRouteProof() ([]string, bool) {
	if i.Permalink == "" && len(i.CreateRules) == 0 {
		return nil, true // Identity proof before route discovery was added.
	}
	if len(i.CreateRules) == 0 || len(i.CreateRules) > 16 || !slices.Contains(i.Actions, StageDraft) || !slices.Contains(i.Actions, PublishDraft) {
		return nil, false
	}
	seen := make(map[CreateRule]bool, len(i.CreateRules))
	rules := make([]string, 0, len(i.CreateRules))
	for _, rule := range i.CreateRules {
		if !rule.Valid() || !rule.matchesTemplate(i.Permalink) || seen[rule] {
			return nil, false
		}
		seen[rule] = true
		rules = append(rules, rule.Prefix+"|"+rule.SlugPrefix)
	}
	return []string{CreateRoutesContract, i.Permalink, strings.Join(rules, ",")}, true
}

// CreateTargetOccupied checks only the availability of an authorized exact
// create path. Reserved slugs and posts in unpublished states both block it.
func (c Connector) CreateTargetOccupied(ctx context.Context, id ReleaseIdentity, path string) (bool, error) {
	if id.Site != c.site || id.Origin != c.origin || !ValidID(id.Remote) || !ValidHash(id.Revision) || !id.AllowsCreate(path) {
		return false, ErrInvalid
	}
	nonce := uuid.NewString()
	until := strconv.FormatInt(time.Now().Add(8*time.Second).UnixMilli(), 10)
	query := url.Values{"path": {path}, "challenge": {nonce}, "expires_ms": {until},
		"proof": {signature(c.key, CreateRoutesContract, "target", nonce, until, id.Site, id.Remote, id.Revision, path)}}
	var out struct {
		Path     string `json:"path"`
		Occupied *bool  `json:"occupied"`
		Proof    string `json:"proof"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/artexseo/v3/create-target", query, nil, &out); err != nil {
		return false, err
	}
	if out.Path != path || out.Occupied == nil {
		return false, ErrIdentity
	}
	value := "0"
	if *out.Occupied {
		value = "1"
	}
	proof := signature(c.key, CreateRoutesContract, "target/result", nonce, id.Site, id.Remote, id.Revision, path, value)
	if !hmac.Equal([]byte(out.Proof), []byte(proof)) {
		return false, ErrIdentity
	}
	return *out.Occupied, nil
}
