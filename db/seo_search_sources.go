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
	Source        string                `json:"source"`
	Revision      int                   `json:"revision"`
	Enabled       bool                  `json:"enabled"`
	IntervalHours int                   `json:"interval_hours"`
	Settings      SEOSearchSettings     `json:"settings"`
	Status        string                `json:"status"`
	Reason        string                `json:"reason,omitempty"`
	TaskID        string                `json:"task_id,omitempty"`
	ActiveTask    bool                  `json:"active_task,omitempty"`
	LastSuccess   *time.Time            `json:"last_success_at,omitempty"`
	NextAt        *time.Time            `json:"next_attempt_at,omitempty"`
	Coverage      json.RawMessage       `json:"coverage,omitempty"`
	Items         []SEOSearchSourceItem `json:"items,omitempty"`
	createdAt     time.Time
	owner         string
	membership    int
	account       string
	sealed        string
}

type SEOSearchSourceItem struct {
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	TaskID      string     `json:"task_id,omitempty"`
	LastSuccess *time.Time `json:"last_success_at,omitempty"`
	NextAt      *time.Time `json:"next_attempt_at,omitempty"`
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
 interval_hours,settings,auth_scope,COALESCE(credential,''),created_at`

func readSearchSource(ctx context.Context, q seoReadRow, site, source string) (*SEOSearchSource, error) {
	var row SEOSearchSource
	var settings []byte
	err := q.QueryRowContext(ctx, `SELECT `+searchSourceColumns+`
FROM seo.search_source_versions WHERE (site_id,source)=($1,$2) ORDER BY revision DESC LIMIT 1`, site, source).
		Scan(&row.Source, &row.Revision, &row.owner, &row.membership, &row.Enabled,
			&row.IntervalHours, &settings, &row.account, &row.sealed, &row.createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, json.Unmarshal(settings, &row.Settings)
}

func (x *SEOBridgeTx) SaveSearchSource(owner SEOBridgeMember, source string, change SEOSearchSourceChange) error {
	if !owner.Operator() || change.Enabled && x.Site.Status != "active" {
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
		if slices.ContainsFunc(p.Keywords, func(term string) bool {
			return utf8.RuneCountInString(term) > 80 || len(strings.Fields(term)) > 10
		}) {
			return ErrSEOTaskInput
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
	if err == nil && source == "gsc" {
		err = x.closeSEOPageSearchObservations("search_property_changed", "NOT $3::boolean OR o.property<>$4", change.Enabled, p.Property)
	}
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
		if !row.Enabled {
			row.Status = "disabled"
			out = append(out, *row)
			continue
		}
		activity, err := x.searchSourceActivity(*row)
		if err != nil {
			return nil, err
		}
		status, coverage, err := x.searchSourceProgress(*row, "", activity)
		if err != nil {
			return nil, err
		}
		row.Status, row.Reason, row.TaskID = status.Status, status.Reason, status.TaskID
		row.ActiveTask = activity.taskID != ""
		row.LastSuccess, row.NextAt, row.Coverage = status.LastSuccess, status.NextAt, coverage
		if source == "market" {
			for _, kind := range []string{"keyword_metrics", "serp", "keyword_suggestions"} {
				item, _, err := x.searchSourceProgress(*row, kind, activity)
				if err != nil {
					return nil, err
				}
				configured := len(row.Settings.Keywords) > 0
				if kind == "keyword_suggestions" {
					configured = len(row.Settings.Seeds) > 0
				}
				if configured || item.TaskID != "" {
					row.Items = append(row.Items, item)
				}
			}
		}
		out = append(out, *row)
	}
	return out, nil
}

type seoSearchSourceActivity struct {
	taskID string
	status string
	reason string
	ready  *time.Time
}

// The active shared stage may be queued or own a retry before there is a
// provider attempt for this source. Report its actual scheduler time.
func (x *SEOBridgeTx) searchSourceActivity(source SEOSearchSource) (seoSearchSourceActivity, error) {
	var activity seoSearchSourceActivity
	if x.Site.Status != "active" {
		activity.status = "paused"
		return activity, nil
	}
	if err := searchSourceOwner(x.ctx, x.q, x.Site.ID, &source); err != nil {
		if errors.Is(err, ErrSEOSearchAuthority) {
			activity.status, activity.reason = "revoked", err.Error()
			return activity, nil
		}
		return activity, err
	}
	err := x.q.QueryRowContext(x.ctx, `SELECT t.id,
 CASE WHEN task.paused THEN 'paused' WHEN task.queued THEN 'queued'
      WHEN stage.state='running' THEN 'dispatching'
      WHEN retry.stage_id IS NOT NULL THEN 'waiting' ELSE 'queued' END,
 COALESCE(retry.reason,''),
 CASE WHEN NOT task.paused AND NOT task.queued AND stage.state='waiting' THEN retry.ready_at END
FROM seo.tasks t
JOIN seo.search_sync_plans plan ON (plan.site_id,plan.task_id)=(t.site_id,t.id)
JOIN seo.task_stages stage ON (stage.site_id,stage.seo_task_id,stage.shared_task_id)=(t.site_id,t.id,t.shared_task_id)
JOIN public.tasks task ON task.id=t.shared_task_id
LEFT JOIN seo.host_stage_retries retry ON retry.stage_id=stage.id
WHERE t.site_id=$1 AND t.state IN ('queued','running') AND stage.current_attempt
 AND stage.stage_type='search_sync' AND stage.state IN ('waiting','running')
 AND task.status='running' AND task.archived_at IS NULL AND task.deleted_at IS NULL
 AND plan.plan @> jsonb_build_array(jsonb_build_object('source',$2::text,'connection_revision',$3::int))
ORDER BY t.created_at DESC,t.id DESC LIMIT 1`, x.Site.ID, source.Source, source.Revision).
		Scan(&activity.taskID, &activity.status, &activity.reason, &activity.ready)
	if errors.Is(err, sql.ErrNoRows) {
		return activity, nil
	}
	return activity, err
}

func (x *SEOBridgeTx) searchSourceProgress(source SEOSearchSource, kind string,
	activity seoSearchSourceActivity) (SEOSearchSourceItem, json.RawMessage, error) {
	item := SEOSearchSourceItem{Kind: kind}
	var coverage []byte
	var period, providerRetry *time.Time
	var stale bool
	err := x.q.QueryRowContext(x.ctx, `SELECT COALESCE(last.state,'unverified'),COALESCE(last.reason,''),COALESCE(last.task_id,''),
       last.next_at,COALESCE(last.finished_at+make_interval(hours=>$5),last.started_at+INTERVAL '15 minutes',$6),
       saved.captured_at,saved.version->'coverage',
       COALESCE(saved.captured_at<clock_timestamp()-make_interval(hours=>$5),false)
FROM (VALUES (1)) seed(n)
LEFT JOIN LATERAL (
 SELECT state,reason,task_id,next_at,finished_at,started_at FROM seo.search_sync_attempts
 WHERE (site_id,source,revision)=($1,$2,$3) AND ($4='' OR kind=$4)
 ORDER BY started_at DESC,id DESC LIMIT 1
) last ON true
LEFT JOIN LATERAL (
 SELECT captured_at,version FROM seo.search_archive_versions
 WHERE (site_id,source,revision)=($1,$2,$3) AND ($4='' OR kind=$4)
 ORDER BY captured_at DESC,id DESC LIMIT 1
) saved ON true`, x.Site.ID, source.Source, source.Revision, kind, source.IntervalHours, source.createdAt).
		Scan(&item.Status, &item.Reason, &item.TaskID, &providerRetry, &period, &item.LastSuccess, &coverage, &stale)
	if err != nil {
		return item, nil, err
	}
	if stale && (item.Status == "ready" || item.Status == "empty") {
		item.Status = "stale"
	}
	if source.Settings.Automatic && kind == "" {
		item.NextAt = period
	}
	switch {
	case activity.taskID == "" && activity.status != "":
		item.Status, item.Reason, item.NextAt = activity.status, activity.reason, nil
	case activity.taskID != "" && (kind == "" || activity.taskID == item.TaskID && (item.Status == "waiting" || item.Status == "dispatching")):
		sameTask := activity.taskID == item.TaskID
		item.Status, item.TaskID, item.NextAt = activity.status, activity.taskID, activity.ready
		if activity.reason != "" || !sameTask || item.Status == "paused" {
			item.Reason = activity.reason
		}
		if item.Status == "waiting" && sameTask && providerRetry != nil && (item.NextAt == nil || providerRetry.After(*item.NextAt)) {
			item.NextAt = providerRetry
		}
	}
	return item, coverage, nil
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
