package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
	_ "time/tzdata"

	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/google/uuid"
)

type SEOSearchTrigger struct {
	Source                   string   `json:"source,omitempty"`
	StartDate                string   `json:"start_date,omitempty"`
	EndDate                  string   `json:"end_date,omitempty"`
	Automatic                bool     `json:"-"`
	TopicDiscovery           bool     `json:"-"`
	TopicSeeds               []string `json:"-"`
	TopicEvidenceMaxAgeHours int      `json:"-"`
	RequiredEvidence         []string `json:"-"`
}

type SEOSearchItem struct {
	Source       string   `json:"source"`
	Revision     int      `json:"connection_revision"`
	Kind         string   `json:"kind"`
	Origin       string   `json:"origin"`
	StartDate    string   `json:"start_date,omitempty"`
	EndDate      string   `json:"end_date,omitempty"`
	Paths        []string `json:"paths,omitempty"`
	ScopeReason  string   `json:"scope_reason,omitempty"`
	SiteResearch bool     `json:"site_research,omitempty"`
	Terms        []string `json:"terms,omitempty"`
	Fingerprint  string   `json:"fingerprint"`
	Required     bool     `json:"required,omitempty"`
	FreshHours   int      `json:"fresh_hours"`
}

type SEOSearchArchive struct {
	SEOSearchItem
	VersionID  string          `json:"version_id,omitempty"`
	Status     string          `json:"status"`
	Reason     string          `json:"reason,omitempty"`
	CapturedAt *time.Time      `json:"captured_at,omitempty"`
	NextAt     *time.Time      `json:"next_attempt_at,omitempty"`
	Version    json.RawMessage `json:"version,omitempty"`
}

type SEOSearchCall struct {
	ID          string
	Item        SEOSearchItem
	Settings    SEOSearchSettings
	Credentials SEOSearchCredentials
	Verify      bool
}

type SEOSearchResult struct {
	Status    string
	Reason    string
	RequestID string
	Cost      *int64
	NextAt    *time.Time
	Version   json.RawMessage
}

type SEOSearchProgress struct {
	Call     *SEOSearchCall
	Ready    bool
	Waiting  bool
	Reason   string
	Evidence []SEOSearchArchive
}

func searchPacificDay(now time.Time) time.Time {
	pacific, _ := time.LoadLocation("America/Los_Angeles")
	year, month, day := now.In(pacific).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func ValidSEOSearchWindow(start, end string) bool {
	from, fromErr := time.Parse(time.DateOnly, start)
	to, toErr := time.Parse(time.DateOnly, end)
	return fromErr == nil && toErr == nil && !from.After(to) && to.Sub(from) < searchsync.GSCMaxWindowDays*24*time.Hour &&
		!to.After(searchPacificDay(time.Now()))
}

func buildSEOSearchItems(ctx context.Context, tx *sql.Tx, site SEOSite, paths []string,
	trigger *SEOSearchTrigger, monitor *SEOReleaseMonitorSchedule) ([]SEOSearchItem, error) {
	var items []SEOSearchItem
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	finalDay := searchPacificDay(now).AddDate(0, 0, -4)
	start, end := finalDay.AddDate(0, 0, -6).Format(time.DateOnly), finalDay.Format(time.DateOnly)
	if trigger != nil && trigger.StartDate != "" {
		if !ValidSEOSearchWindow(trigger.StartDate, trigger.EndDate) {
			return nil, ErrSEOTaskInput
		}
		start, end = trigger.StartDate, trigger.EndDate
	}
	scheduled := trigger != nil && trigger.Automatic && !trigger.TopicDiscovery
	var due map[string]int
	if scheduled {
		var err error
		due, err = scheduledSEOSearchSources(ctx, tx, site.ID)
		if err != nil {
			return nil, err
		}
	}
	for _, key := range []string{"gsc", "market", "pages"} {
		if trigger != nil && trigger.Source != "" && key != trigger.Source || scheduled && due[key] == 0 {
			continue
		}
		source, err := readSearchSource(ctx, tx, site.ID, key)
		if err != nil {
			return nil, err
		}
		if source == nil || !source.Enabled || scheduled && due[key] != source.Revision {
			continue
		}
		if err := searchSourceOwner(ctx, tx, site.ID, source); err != nil {
			if errors.Is(err, ErrSEOSearchAuthority) && (scheduled || trigger == nil && !source.Settings.Required) {
				continue
			}
			return nil, err
		}
		base := SEOSearchItem{Source: key, Revision: source.Revision, Origin: site.Origin,
			Required: source.Settings.Required, FreshHours: source.IntervalHours}
		if trigger != nil && trigger.TopicDiscovery && trigger.TopicEvidenceMaxAgeHours > 0 {
			base.FreshHours = min(base.FreshHours, trigger.TopicEvidenceMaxAgeHours)
		}
		if trigger != nil && !trigger.Automatic {
			base.Required = true
		}
		add := func(item SEOSearchItem) error {
			if trigger != nil && slices.Contains(trigger.RequiredEvidence, item.Kind) {
				item.Required = true
			}
			content := item
			content.Required, content.FreshHours = false, 0
			// Transport retries and policy edits reuse exactly the same data request.
			content.Revision = 0
			hashInput := struct {
				Item     SEOSearchItem
				Property string
				Location int
				Language string
				Device   string
				Account  string
			}{content, source.Settings.Property, source.Settings.LocationCode,
				source.Settings.LanguageCode, source.Settings.Device, source.account}
			data, err := json.Marshal(hashInput)
			if err == nil {
				item.Fingerprint = seoDigest(data)
				items = append(items, item)
			}
			return err
		}
		switch key {
		case "gsc":
			requestedPaths := paths
			if monitor != nil && monitor.Hours >= 168 {
				requestedPaths = []string{monitor.Path}
			}
			base.Kind = "search_analytics"
			fullMetrics := false
			if scheduled {
				p, err := readSEOPagePolicy(ctx, tx, site.ID)
				if err != nil {
					return nil, err
				}
				if p != nil && p.Settings.Enabled {
					err = requireSEOPagePolicyOwner(ctx, tx, p)
					if err != nil && !errors.Is(err, ErrSEOReleaseAuthority) {
						return nil, err
					}
					fullMetrics = err == nil
				}
			}
			if fullMetrics || trigger != nil && trigger.TopicDiscovery {
				base.SiteResearch = true
				base.StartDate, base.EndDate = start, end
				if err := add(base); err != nil {
					return nil, err
				}
				if fullMetrics {
					base.StartDate = finalDay.AddDate(0, 0, -13).Format(time.DateOnly)
					base.EndDate = finalDay.AddDate(0, 0, -7).Format(time.DateOnly)
					if err := add(base); err != nil {
						return nil, err
					}
				}
				continue
			}
			base.Paths, err = searchsync.ScopeGSCPaths(source.Settings.Property, site.Origin, requestedPaths)
			if err != nil {
				var scopeErr *searchsync.ProviderError
				if !errors.As(err, &scopeErr) {
					return nil, err
				}
				if scheduled && scopeErr.Code == searchsync.GSCNoPathCoverage {
					// A pages-only batch must not delay GSC for covered paths
					// that are eligible for a subsequent batch.
					if covered, _ := searchsync.ScopeGSCPaths(source.Settings.Property, site.Origin, site.Pages); len(covered) != 0 {
						continue
					}
				}
				base.ScopeReason = scopeErr.Code
			}
			slices.Sort(base.Paths)
			if monitor != nil && monitor.Hours >= 168 {
				base.Required = false
				var due time.Time
				if err := tx.QueryRowContext(ctx, `SELECT due_at FROM seo.release_monitor_schedules
WHERE (site_id,operation_id,hours_after)=($1,$2,$3)`, site.ID, monitor.Operation, monitor.Hours).Scan(&due); err != nil {
					return nil, err
				}
				published := searchPacificDay(due.Add(-time.Duration(monitor.Hours) * time.Hour))
				// Freeze comparable seven-day periods whose first day follows publication.
				windowCount := min(monitor.Hours/168, 4)
				for offset := 0; offset < windowCount; offset++ {
					from := published.AddDate(0, 0, 1+7*offset)
					base.StartDate, base.EndDate = from.Format(time.DateOnly), from.AddDate(0, 0, 6).Format(time.DateOnly)
					if err := add(base); err != nil {
						return nil, err
					}
				}
				continue
			}
			base.StartDate, base.EndDate = start, end
			if err := add(base); err != nil {
				return nil, err
			}
		case "market":
			if trigger != nil && trigger.TopicDiscovery {
				source.Settings.Seeds, err = normalizeSearchTerms(slices.Concat(source.Settings.Seeds, trigger.TopicSeeds), 12)
				if err != nil {
					return nil, err
				}
			}
			if len(source.Settings.Keywords) > 0 {
				base.Kind, base.Terms = "keyword_metrics", source.Settings.Keywords
				if err := add(base); err != nil {
					return nil, err
				}
				for _, term := range source.Settings.Keywords {
					base.Kind, base.Terms = "serp", []string{term}
					if err := add(base); err != nil {
						return nil, err
					}
				}
			}
			for _, seed := range source.Settings.Seeds {
				base.Kind, base.Terms = "keyword_suggestions", []string{seed}
				if err := add(base); err != nil {
					return nil, err
				}
			}
		case "pages":
			for _, page := range paths {
				// A create task's proposed destination is not an existing page.
				if !slices.Contains(site.Pages, page) && monitor == nil {
					continue
				}
				base.Kind, base.Paths = "public_page", []string{page}
				if err := add(base); err != nil {
					return nil, err
				}
			}
		}
	}
	if trigger != nil && slices.ContainsFunc(trigger.RequiredEvidence, func(kind string) bool {
		return !slices.ContainsFunc(items, func(item SEOSearchItem) bool { return item.Kind == kind })
	}) {
		return nil, ErrSEOTopicEvidence
	}
	return items, nil
}

func saveSEOSearchPlan(ctx context.Context, tx *sql.Tx, site, task string, standalone bool, items []SEOSearchItem) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.search_sync_plans(site_id,task_id,standalone,plan) VALUES($1,$2,$3,$4)`, site, task, standalone, raw)
	return err
}

// Scheduled collection rotates large approved catalogs in bounded task scopes.
// Include failed dispatches in the rotation so an unavailable page cannot
// keep occupying the first batch. Track GSC and pages independently.
func scheduledSEOSearchPaths(ctx context.Context, tx *sql.Tx, site SEOSite) ([]string, error) {
	gsc, err := readSearchSource(ctx, tx, site.ID, "gsc")
	if err != nil {
		return nil, err
	}
	var gscPaths []string
	if gsc != nil && gsc.Enabled {
		gscPaths, _ = searchsync.ScopeGSCPaths(gsc.Settings.Property, site.Origin, site.Pages)
	}
	rows, err := tx.QueryContext(ctx, seoDueSearchSources+`, path_sources AS (
 SELECT source,revision FROM due_search_sources
 WHERE site_id=$1 AND source IN ('gsc','pages') AND due<=statement_timestamp()
), attempted AS (
 SELECT a.source, covered.path,max(a.started_at) AS attempted_at
 FROM seo.search_sync_attempts a JOIN path_sources c ON (c.source,c.revision)=(a.source,a.revision)
 CROSS JOIN LATERAL jsonb_array_elements_text(CASE WHEN jsonb_typeof(a.requested->'paths')='array'
       THEN a.requested->'paths' ELSE '[]'::jsonb END) AS covered(path)
 WHERE a.site_id=$1 GROUP BY a.source,covered.path
)
SELECT p.path FROM unnest($2::text[]) WITH ORDINALITY AS p(path,slot)
LEFT JOIN LATERAL (
 SELECT min(a.attempted_at) AS attempted_at FROM path_sources c
 LEFT JOIN attempted a ON a.source=c.source AND a.path=p.path
 WHERE c.source<>'gsc' OR p.path=ANY($3::text[])
 HAVING count(c.source)=count(a.attempted_at)
) last ON true
WHERE NOT EXISTS(SELECT 1 FROM path_sources)
 OR EXISTS(SELECT 1 FROM path_sources c WHERE c.source='pages')
 OR COALESCE(cardinality($3::text[]),0)=0
 OR p.path=ANY($3::text[])
ORDER BY last.attempted_at NULLS FIRST,p.slot LIMIT $4`, site.ID, site.Pages, gscPaths, seoMaxTaskPaths)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

func (d *DB) CreateSEOSearchTask(ctx context.Context, site, key, account, session string, trigger SEOSearchTrigger) (string, *Task, error) {
	return d.createSEOSearchTask(ctx, SEOTaskRequest{SiteID: site}, key, account, session, trigger)
}

// CreateSEOWorkspaceSearchTask admits an interactive sync after the server
// authenticates the workspace administrator on the configured HTTPS origin.
func (d *DB) CreateSEOWorkspaceSearchTask(ctx context.Context, site, key string, trigger SEOSearchTrigger) (string, *Task, error) {
	if trigger.Automatic || trigger.TopicDiscovery {
		return "", nil, ErrSEOBridgeDenied
	}
	request := SEOTaskRequest{SiteID: site, workspaceSubmission: true}
	return d.createSEOSearchTask(ctx, request, key, "", "", trigger)
}

func (d *DB) createSEOSearchTask(ctx context.Context, request SEOTaskRequest, key, account, session string, trigger SEOSearchTrigger) (string, *Task, error) {
	if trigger.Source != "" && !knownSearchSource(trigger.Source) || trigger.StartDate == "" && trigger.EndDate != "" ||
		trigger.StartDate != "" && (trigger.Source != "gsc" || !ValidSEOSearchWindow(trigger.StartDate, trigger.EndDate)) {
		return "", nil, ErrSEOTaskInput
	}
	request.Kind, request.Goal = SEOWorkflowKind, "同步站点搜索证据"
	return d.createSEOSharedTask(ctx, request, key, account, session, nil, nil, &trigger, nil, nil, nil)
}

type SEOSearchDueSite struct {
	Site string
	Key  string
}

// Share the same due and authorization gates when selecting a site, building
// its plan, and selecting the paths for that plan.
const seoDueSearchSources = `WITH current_sources AS (
 SELECT DISTINCT ON (site_id,source) site_id,source,revision,settings,enabled,interval_hours,
        created_at,owner_id,membership_revision
 FROM seo.search_source_versions ORDER BY site_id,source,revision DESC
), due_search_sources AS (
 SELECT c.site_id,c.source,c.revision,COALESCE(last.next_at,c.created_at) AS due
 FROM current_sources c JOIN seo.sites s ON s.id=c.site_id AND s.status='active'
 JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(c.site_id,c.owner_id,c.membership_revision)
   AND m.role='site_owner' AND m.revoked_at IS NULL
 JOIN seo.accounts account ON account.id=m.account_id AND account.status='active'
 LEFT JOIN LATERAL (
   SELECT COALESCE(finished_at+make_interval(hours=>c.interval_hours), started_at+INTERVAL '15 minutes') AS next_at
   FROM seo.search_sync_attempts a
   WHERE (a.site_id,a.source,a.revision)=(c.site_id,c.source,c.revision)
   ORDER BY a.started_at DESC,a.id DESC LIMIT 1
 ) last ON true
 WHERE c.enabled AND (c.settings->>'automatic'='true' OR last.next_at IS NULL)
)`

func scheduledSEOSearchSources(ctx context.Context, tx *sql.Tx, site string) (map[string]int, error) {
	rows, err := tx.QueryContext(ctx, seoDueSearchSources+`
SELECT source,revision FROM due_search_sources WHERE site_id=$1 AND due<=statement_timestamp()`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var source string
		var revision int
		if err := rows.Scan(&source, &revision); err != nil {
			return nil, err
		}
		out[source] = revision
	}
	return out, rows.Err()
}

func (d *DB) DueSEOSearchSites(ctx context.Context) ([]SEOSearchDueSite, error) {
	rows, err := d.QueryContext(ctx, seoDueSearchSources+`, due AS (
 SELECT c.site_id,min(c.due) AS due FROM due_search_sources c
 WHERE c.due<=statement_timestamp()
 AND NOT EXISTS(SELECT 1 FROM seo.tasks t WHERE t.site_id=c.site_id AND t.state IN ('queued','running'))
 GROUP BY c.site_id
)
SELECT site_id,'search-schedule-'||floor(extract(epoch FROM clock_timestamp())/3600)::bigint::text
FROM due ORDER BY due,site_id LIMIT 12`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOSearchDueSite
	for rows.Next() {
		var x SEOSearchDueSite
		if err := rows.Scan(&x.Site, &x.Key); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func lockSEOSearchWork(ctx context.Context, tx *sql.Tx, shared, intent int64, token string) (lockedSEOWorkflow, error) {
	w, err := lockSEOWorkflow(ctx, tx, shared)
	if err != nil {
		return w, err
	}
	stage, err := lockWorkflowIntent(ctx, tx, w, intent, token)
	if err != nil {
		return w, err
	}
	if stage.Type != SEOSearchStage {
		return w, ErrSEOTaskInactive
	}
	var research bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.topic_research_runs WHERE (site_id,task_id)=($1,$2))`,
		w.site, w.task).Scan(&research); err != nil {
		return w, err
	}
	if research {
		if err := requireSEOTopicAuthority(ctx, tx, w.site, w.task); err != nil {
			return w, err
		}
	}
	var active string
	err = tx.QueryRowContext(ctx, `SELECT status FROM seo.sites WHERE id=$1 FOR SHARE`, w.site).Scan(&active)
	if err == nil && active != "active" {
		err = ErrSEOSitePaused
	}
	return w, err
}

// PrepareSEOSearchStep uses the existing workflow claim. There is no second site
// task to wait on. Provider I/O happens only after a dispatch record commits.
func (d *DB) PrepareSEOSearchStep(ctx context.Context, shared, intent int64, token string, last bool) (SEOSearchProgress, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return SEOSearchProgress{}, err
	}
	defer tx.Rollback()
	w, err := lockSEOSearchWork(ctx, tx, shared, intent, token)
	if err != nil {
		return SEOSearchProgress{}, err
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT plan FROM seo.search_sync_plans WHERE (site_id,task_id)=($1,$2)`, w.site, w.task).Scan(&raw); err != nil {
		return SEOSearchProgress{}, err
	}
	var plan []SEOSearchItem
	if err := json.Unmarshal(raw, &plan); err != nil {
		return SEOSearchProgress{}, err
	}
	selection := make([]SEOSearchArchive, 0, len(plan))
	var waitReason string
	for _, item := range plan {
		archive, call, err := nextSEOSearchItem(ctx, tx, w, item, token, last)
		if err != nil {
			return SEOSearchProgress{}, err
		}
		if call != nil {
			return SEOSearchProgress{Call: call}, tx.Commit()
		}
		selection = append(selection, archive)
		if item.Required && archive.VersionID == "" {
			waitReason = archive.Reason
			if archive.Status == "failed" || archive.Status == "unknown" || archive.Status == "revoked" {
				return SEOSearchProgress{Reason: waitReason, Evidence: selection}, tx.Commit()
			}
		}
		// Optional sources may also finish on the same task's short recovery
		// chain. Their exhaustion does not block production.
		if !last && archive.Status == "waiting" && waitReason == "" {
			waitReason = archive.Reason
		}
	}
	if waitReason != "" {
		return SEOSearchProgress{Waiting: !last, Reason: waitReason, Evidence: selection}, tx.Commit()
	}
	// Freeze IDs only. Consumers join these exact immutable versions.
	for i := range selection {
		selection[i].Version = nil
	}
	raw, err = json.Marshal(selection)
	if err != nil {
		return SEOSearchProgress{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seo.search_evidence_sets(site_id,task_id,selection)
VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, w.site, w.task, raw); err != nil {
		return SEOSearchProgress{}, err
	}
	return SEOSearchProgress{Ready: true, Evidence: selection}, tx.Commit()
}

func nextSEOSearchItem(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, item SEOSearchItem, token string,
	last bool) (SEOSearchArchive, *SEOSearchCall, error) {
	out := SEOSearchArchive{SEOSearchItem: item}
	source, err := readSearchSource(ctx, tx, w.site, item.Source)
	if err != nil {
		return out, nil, err
	}
	if source == nil || !source.Enabled || source.Revision != item.Revision {
		out.Status, out.Reason = "revoked", ErrSEOSearchAuthority.Error()
		return out, nil, nil
	}
	if err := searchSourceOwner(ctx, tx, w.site, source); err != nil {
		if !errors.Is(err, ErrSEOSearchAuthority) {
			return out, nil, err
		}
		out.Status, out.Reason = "revoked", ErrSEOSearchAuthority.Error()
		return out, nil, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT id,status,captured_at FROM seo.search_archive_versions
WHERE (site_id,source,revision,fingerprint)=($1,$2,$3,$4)
 AND (captured_at>=clock_timestamp()-make_interval(hours=>$5) OR
 EXISTS(SELECT 1 FROM seo.search_sync_attempts a WHERE a.id=search_archive_versions.id AND a.task_id=$6))
ORDER BY captured_at DESC,id DESC LIMIT 1`, w.site, item.Source, item.Revision, item.Fingerprint, item.FreshHours, w.task).
		Scan(&out.VersionID, &out.Status, &out.CapturedAt)
	if err == nil {
		return out, nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, nil, err
	}
	var previous, previousClaim, state, reason string
	var next *time.Time
	err = tx.QueryRowContext(ctx, `SELECT id,claim_hash,state,reason,next_at FROM seo.search_sync_attempts
WHERE site_id=$1 AND fingerprint=$2 AND (task_id=$3 OR (source='market' AND state IN('unknown','dispatching')))
ORDER BY started_at DESC,id DESC LIMIT 1`, w.site, item.Fingerprint, w.task).Scan(&previous, &previousClaim, &state, &reason, &next)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, nil, err
	}
	hashed := seoDigest([]byte(token))
	if state == "dispatching" && previousClaim != hashed {
		state, reason = "waiting", "search_interrupted"
		if item.Source == "market" {
			state, reason = "unknown", "market_delivery_unknown"
		}
		if _, err := tx.ExecContext(ctx, `UPDATE seo.search_sync_attempts
SET state=$1,reason=$2,finished_at=clock_timestamp() WHERE id=$3 AND state='dispatching'`, state, reason, previous); err != nil {
			return out, nil, err
		}
	}
	if state == "dispatching" || state == "unknown" || state == "failed" || state == "revoked" ||
		state == "waiting" && (last && previousClaim == hashed || next != nil && time.Now().Before(*next)) {
		out.Status, out.Reason, out.NextAt = state, reason, next
		if reason == "" {
			out.Status, out.Reason = "waiting", "search_call_in_progress"
		}
		return out, nil, nil
	}
	if state == "waiting" && previousClaim == hashed {
		out.Status, out.Reason, out.NextAt = state, reason, next
		return out, nil, nil
	}
	// A paid dispatch is serialized by account and request across tasks. The
	// attempt is always recorded, including fees that remain unknown.
	if item.Source == "market" {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "search-market:"+source.account); err != nil {
			return out, nil, err
		}
		var busy bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.search_sync_attempts a
JOIN seo.search_source_versions c ON (c.site_id,c.source,c.revision)=(a.site_id,a.source,a.revision)
WHERE c.auth_scope=$1 AND a.source='market' AND a.state='dispatching' AND a.started_at>clock_timestamp()-INTERVAL '3 minutes')`, source.account).Scan(&busy); err != nil {
			return out, nil, err
		}
		if busy {
			out.Status, out.Reason = "waiting", "market_account_busy"
			return out, nil, nil
		}
	}
	credentials, err := source.credentials()
	if err != nil {
		return out, nil, err
	}
	var verified bool
	if item.Source == "market" {
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM seo.search_archive_versions
WHERE (site_id,source,revision)=($1,$2,$3))`, w.site, item.Source, item.Revision).Scan(&verified); err != nil {
			return out, nil, err
		}
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return out, nil, err
	}
	id := uuid.NewString()
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.search_sync_attempts
(id,site_id,task_id,source,revision,kind,fingerprint,claim_hash,requested,state)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'dispatching')`,
		id, w.site, w.task, item.Source, item.Revision, item.Kind, item.Fingerprint, hashed, raw)
	return out, &SEOSearchCall{ID: id, Item: item, Settings: source.Settings, Credentials: credentials, Verify: !verified}, err
}

func (d *DB) FinishSEOSearchCall(ctx context.Context, shared, intent int64, token string, call SEOSearchCall, result SEOSearchResult) error {
	switch result.Status {
	case "ready", "empty", "waiting", "failed", "unknown":
	default:
		return ErrSEOTaskInput
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	w, err := lockSEOSearchWork(ctx, tx, shared, intent, token)
	if err != nil {
		return err
	}
	item := call.Item
	source, err := readSearchSource(ctx, tx, w.site, item.Source)
	if err != nil {
		return err
	}
	if source == nil || !source.Enabled || source.Revision != item.Revision {
		result.Status, result.Reason, result.Version = "revoked", ErrSEOSearchAuthority.Error(), nil
	} else if err := searchSourceOwner(ctx, tx, w.site, source); err != nil {
		if !errors.Is(err, ErrSEOSearchAuthority) {
			return err
		}
		result.Status, result.Reason, result.Version = "revoked", ErrSEOSearchAuthority.Error(), nil
	}
	diagnostic := result.Version
	if result.Status == "ready" || result.Status == "empty" {
		diagnostic = nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE seo.search_sync_attempts SET state=$5,reason=$6,
 finished_at=clock_timestamp(),next_at=$7,provider_request_id=$8,cost_micro_usd=$9,diagnostic=$10
WHERE (id,site_id,task_id,claim_hash)=($1,$2,$3,$4) AND state='dispatching'`, call.ID, w.site, w.task,
		seoDigest([]byte(token)), result.Status, result.Reason, result.NextAt, result.RequestID, result.Cost, nullSearchJSON(diagnostic))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrIntentClaimLost
	}
	if result.Status == "ready" || result.Status == "empty" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO seo.search_archive_versions(id,site_id,source,revision,kind,fingerprint,status,requested,version)
SELECT id,site_id,source,revision,kind,fingerprint,state,requested,$2 FROM seo.search_sync_attempts
WHERE id=$1`, call.ID, result.Version); err != nil {
			return err
		}
		if item.Source == "gsc" && item.Kind == "search_analytics" && result.Status == "ready" {
			if err := scheduleSEOPageSearchReassessment(ctx, tx, w.site, call.ID); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func nullSearchJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func (d *DB) FrozenSEOSearchEvidence(ctx context.Context, site, task string) ([]SEOSearchArchive, error) {
	var raw []byte
	err := d.QueryRowContext(ctx, `SELECT selection FROM seo.search_evidence_sets WHERE (site_id,task_id)=($1,$2)`, site, task).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var evidence []SEOSearchArchive
	if err := json.Unmarshal(raw, &evidence); err != nil {
		return nil, err
	}
	for i := range evidence {
		x := &evidence[i]
		if x.VersionID == "" {
			continue
		}
		err = d.QueryRowContext(ctx, `SELECT version FROM seo.search_archive_versions
WHERE (site_id,id,source,revision,fingerprint)=($1,$2,$3,$4,$5)`, site, x.VersionID, x.Source, x.Revision, x.Fingerprint).Scan(&x.Version)
		if err != nil {
			return nil, err
		}
	}
	return evidence, nil
}
