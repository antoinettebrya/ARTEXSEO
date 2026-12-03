package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const SEOSearchStage = "search_sync"

var (
	ErrSEOSearchAuthority = errors.New("search_source_authority_changed")
	ErrSEOSearchWaiting   = errors.New("search_evidence_waiting")
	searchLanguage        = regexp.MustCompile(`^[a-z]{2,3}(?:-[a-zA-Z]{2,8})?$`)
	searchSecretColumn    = secretColumn{table: "seo.search_source_versions", col: "credential"}
)

type SEOSearchSettings struct {
	Property     string   `json:"property,omitempty"`
	LocationCode int      `json:"location_code,omitempty"`
	LanguageCode string   `json:"language_code,omitempty"`
	Device       string   `json:"device,omitempty"`
	Keywords     []string `json:"keywords,omitempty"`
	Seeds        []string `json:"seeds,omitempty"`
	Required     bool     `json:"required,omitempty"`
	Automatic    bool     `json:"automatic"`
}

type SEOSearchCredentials struct {
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Login        string `json:"login,omitempty"`
	Password     string `json:"password,omitempty"`
}

type SEOSearchSourceChange struct {
	ExpectedRevision int                   `json:"expected_revision"`
	Enabled          bool                  `json:"enabled"`
	IntervalHours    int                   `json:"interval_hours"`
	Settings         SEOSearchSettings     `json:"settings"`
	Credentials      *SEOSearchCredentials `json:"credentials,omitempty"`
}

type SEOSearchSource struct {
	Source        string            `json:"source"`
	Revision      int               `json:"revision"`
	Enabled       bool              `json:"enabled"`
	IntervalHours int               `json:"interval_hours"`
	Settings      SEOSearchSettings `json:"settings"`
	Status        string            `json:"status"`
	Reason        string            `json:"reason,omitempty"`
	TaskID        string            `json:"task_id,omitempty"`
	LastSuccess   *time.Time        `json:"last_success_at,omitempty"`
	NextAt        *time.Time        `json:"next_attempt_at,omitempty"`
	Coverage      json.RawMessage   `json:"coverage,omitempty"`
	owner         string
	membership    int
	account       string
	sealed        string
}

func knownSearchSource(source string) bool {
	return source == "gsc" || source == "market" || source == "pages"
}

func normalizeSearchTerms(terms []string, limit int) ([]string, error) {
	if len(terms) > limit {
		return nil, ErrSEOTaskInput
	}
	seen := make(map[string]bool, len(terms))
	result := make([]string, 0, len(terms))
	for _, term := range terms {
		term = strings.Join(strings.Fields(term), " ")
		key := strings.ToLower(term)
		if term == "" || !utf8.ValidString(term) || utf8.RuneCountInString(term) > 100 || strings.ContainsFunc(term, unicode.IsControl) {
			return nil, ErrSEOTaskInput
		}
		if !seen[key] {
			result = append(result, term)
			seen[key] = true
		}
	}
	slices.SortFunc(result, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return result, nil
}

func validSearchCredentials(c SEOSearchCredentials, source string) bool {
	valid := func(values ...string) bool {
		for _, value := range values {
			if strings.TrimSpace(value) != value || value == "" || len(value) > 2048 || strings.ContainsFunc(value, unicode.IsControl) {
				return false
			}
		}
		return true
	}
	switch source {
	case "gsc":
		return valid(c.ClientID, c.ClientSecret, c.RefreshToken) && c.Login == "" && c.Password == ""
	case "market":
		return valid(c.Login, c.Password) && c.ClientID == "" && c.ClientSecret == "" && c.RefreshToken == ""
	}
	return c == (SEOSearchCredentials{})
}

const searchSourceColumns = `source,revision,owner_id::text,membership_revision,enabled,
 interval_hours,settings,auth_scope,COALESCE(credential,'')`

func readSearchSource(ctx context.Context, q seoReadRow, site, source string) (*SEOSearchSource, error) {
	var row SEOSearchSource
	var settings []byte
	err := q.QueryRowContext(ctx, `SELECT `+searchSourceColumns+`
FROM seo.search_source_versions WHERE (site_id,source)=($1,$2) ORDER BY revision DESC LIMIT 1`, site, source).
		Scan(&row.Source, &row.Revision, &row.owner, &row.membership, &row.Enabled,
			&row.IntervalHours, &settings, &row.account, &row.sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, json.Unmarshal(settings, &row.Settings)
}

func (x *SEOBridgeTx) SaveSearchSource(owner SEOBridgeMember, source string, change SEOSearchSourceChange) error {
	if !owner.Operator() || x.Site.Status != "active" {
		return ErrSEOBridgeDenied
	}
	if !knownSearchSource(source) || change.IntervalHours < 1 || change.IntervalHours > 720 {
		return ErrSEOTaskInput
	}
	if _, err := x.q.ExecContext(x.ctx, `SELECT 1 FROM seo.sites WHERE id=$1 FOR UPDATE`, x.Site.ID); err != nil {
		return err
	}
	current, err := readSearchSource(x.ctx, x.q, x.Site.ID, source)
	if err != nil {
		return err
	}
	var revision int
	var sealed, account string
	if current != nil {
		revision, sealed, account = current.Revision, current.sealed, current.account
	}
	if revision != change.ExpectedRevision {
		return ErrSEOAutonomousConflict
	}
	p := change.Settings
	switch source {
	case "gsc":
		if change.Enabled && (p.Property == "" || len(p.Property) > 512) || p.LocationCode != 0 || p.Device != "" ||
			p.LanguageCode != "" || len(p.Keywords)+len(p.Seeds) != 0 {
			return ErrSEOTaskInput
		}
	case "market":
		if p.Property != "" || change.Enabled && (p.LocationCode < 1 || p.LocationCode > 99999 ||
			!searchLanguage.MatchString(p.LanguageCode) || p.Device != "desktop" && p.Device != "mobile") {
			return ErrSEOTaskInput
		}
		p.Keywords, err = normalizeSearchTerms(p.Keywords, 8)
		if err != nil {
			return err
		}
		p.Seeds, err = normalizeSearchTerms(p.Seeds, 4)
		if err != nil || change.Enabled && len(p.Keywords)+len(p.Seeds) == 0 {
			return ErrSEOTaskInput
		}
	case "pages":
		if p.Property != "" || p.LocationCode != 0 || p.Device != "" || p.LanguageCode != "" || len(p.Keywords)+len(p.Seeds) != 0 {
			return ErrSEOTaskInput
		}
	}
	if change.Credentials != nil {
		if !validSearchCredentials(*change.Credentials, source) || !change.Enabled || source == "pages" {
			return ErrSEOTaskInput
		}
		data, err := json.Marshal(change.Credentials)
		if err != nil {
			return err
		}
		sealed, err = sealSecret(searchSecretColumn, string(data))
		if err != nil {
			return err
		}
		if source == "market" {
			account = seoDigest([]byte(strings.ToLower(change.Credentials.Login)))
		}
	}
	if !change.Enabled {
		sealed, account = "", ""
	} else if source != "pages" && sealed == "" {
		return ErrSEOTaskInput
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = x.q.ExecContext(x.ctx, `INSERT INTO seo.search_source_versions
(site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings,auth_scope,credential)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''))`,
		x.Site.ID, source, revision+1, owner.ID, owner.Revision, change.Enabled, change.IntervalHours, body, account, sealed)
	return err
}

func (x *SEOBridgeTx) SearchSources() ([]SEOSearchSource, error) {
	out := make([]SEOSearchSource, 0, 3)
	for _, source := range []string{"gsc", "market", "pages"} {
		row, err := readSearchSource(x.ctx, x.q, x.Site.ID, source)
		if err != nil {
			return nil, err
		}
		if row == nil {
			out = append(out, SEOSearchSource{Source: source, Status: "unconfigured", IntervalHours: 24})
			continue
		}
		row.Status = "unverified"
		if !row.Enabled {
			row.Status = "disabled"
			out = append(out, *row)
			continue
		}
		var state string
		err = x.q.QueryRowContext(x.ctx, `SELECT a.state,a.reason,a.task_id,
 COALESCE(a.next_at,a.finished_at+make_interval(hours=>$4))
FROM seo.search_sync_attempts a WHERE (a.site_id,a.source,a.revision)=($1,$2,$3)
ORDER BY a.started_at DESC,a.id DESC LIMIT 1`, x.Site.ID, source, row.Revision, row.IntervalHours).
			Scan(&state, &row.Reason, &row.TaskID, &row.NextAt)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if state != "" {
			row.Status = state
		} else if row.Settings.Automatic {
			now := time.Now().UTC()
			row.NextAt = &now
		}
		err = x.q.QueryRowContext(x.ctx, `SELECT captured_at,version->'coverage'
FROM seo.search_archive_versions WHERE (site_id,source,revision)=($1,$2,$3)
ORDER BY captured_at DESC,id DESC LIMIT 1`, x.Site.ID, source, row.Revision).Scan(&row.LastSuccess, &row.Coverage)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if (row.Status == "ready" || row.Status == "empty") && row.LastSuccess != nil &&
			time.Since(*row.LastSuccess) > time.Duration(row.IntervalHours)*time.Hour {
			row.Status = "stale"
		}
		out = append(out, *row)
	}
	return out, nil
}

func searchSourceOwner(ctx context.Context, q seoReadRow, site string, source *SEOSearchSource) error {
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
WHERE (m.site_id,m.account_id,m.revision)=($1,$2,$3) AND m.role='site_owner'
 AND m.revoked_at IS NULL AND a.status='active')`, site, source.owner, source.membership).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrSEOSearchAuthority
	}
	return nil
}

func (s SEOSearchSource) credentials() (SEOSearchCredentials, error) {
	var c SEOSearchCredentials
	if s.Source == "pages" {
		return c, nil
	}
	if !isSealed(searchSecretColumn, s.sealed) {
		return c, ErrSEOSearchAuthority
	}
	raw, err := openSecret(searchSecretColumn, s.sealed)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal([]byte(raw), &c)
	return c, err
}
