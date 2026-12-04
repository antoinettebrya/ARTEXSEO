package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type SEOOverview struct {
	Sites  []SEOOverviewSite  `json:"sites"`
	Totals map[string]int64   `json:"totals"`
	Recent []SEOOverviewEvent `json:"recent"`
	Trend  []SEOOverviewDay   `json:"trend"`
}

type SEOOverviewSite struct {
	ID     string           `json:"id"`
	Name   string           `json:"name"`
	Origin string           `json:"origin"`
	Status string           `json:"status"`
	Stats  map[string]int64 `json:"stats"`
}

type SEOOverviewEvent struct {
	SiteID string    `json:"site_id"`
	ID     string    `json:"id"`
	TaskID string    `json:"task_id,omitempty"`
	Kind   string    `json:"kind"`
	Label  string    `json:"label"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

type SEOOverviewDay struct {
	Date             string `json:"date"`
	Clicks           int64  `json:"-"`
	Impressions      int64  `json:"-"`
	GSCCoveredSites  int64  `json:"gsc_covered_sites"`
	GSCReportedSites int64  `json:"gsc_reported_sites"`
	GSCCompleteSites int64  `json:"gsc_complete_sites"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
}

func (d SEOOverviewDay) MarshalJSON() ([]byte, error) {
	type day SEOOverviewDay
	value := struct {
		day
		Clicks      *int64 `json:"clicks"`
		Impressions *int64 `json:"impressions"`
	}{day: day(d)}
	if d.GSCCoveredSites > 0 {
		value.Clicks = &d.Clicks
		value.Impressions = &d.Impressions
	}
	return json.Marshal(value)
}

var seoOverviewCounters = []string{
	"sites", "tasks", "tasks_queued", "tasks_running", "tasks_paused", "tasks_completed", "tasks_partial", "tasks_failed", "tasks_cancelled",
	"pages", "assets", "managed_assets", "issues", "open_issues", "opportunities", "open_opportunities", "topics", "admitted_topics",
	"proposals", "approvals", "pending_approvals", "reports", "wordpress_connected", "wordpress_executions", "wordpress_releases",
	"wordpress_verified", "wordpress_recoveries", "wordpress_drafts", "template_objects", "template_deployments", "template_verified",
	"template_recoveries", "monitors", "monitor_runs", "monitor_observations", "tool_invocations", "image_assets",
}

func seoOverviewStats() map[string]int64 {
	stats := make(map[string]int64, len(seoOverviewCounters))
	for _, key := range seoOverviewCounters {
		stats[key] = 0
	}
	return stats
}

// SEOOverview applies the console's existing site roster to every aggregate.
// All queries share a read snapshot, including an explicit change of scope.
func (d *DB) SEOOverview(ctx context.Context, accountID, siteID string, days int) (SEOOverview, error) {
	switch days {
	case 7, 30, 90, 180, 365:
	default:
		return SEOOverview{}, ErrSEOTaskInput
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return SEOOverview{}, err
	}
	defer tx.Rollback()
	var asOf time.Time
	if err := tx.QueryRowContext(ctx, `SELECT transaction_timestamp()`).Scan(&asOf); err != nil {
		return SEOOverview{}, err
	}
	firstDay := asOf.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-days)
	end := firstDay.AddDate(0, 0, days)
	result := SEOOverview{Sites: []SEOOverviewSite{}, Totals: seoOverviewStats(), Recent: []SEOOverviewEvent{}, Trend: make([]SEOOverviewDay, days)}
	for i := range result.Trend {
		result.Trend[i].Date = firstDay.AddDate(0, 0, i).Format(time.DateOnly)
	}
	bySite, visibleIDs, trendIDs, err := loadSEOOverviewSites(ctx, tx, accountID, siteID, &result)
	if err != nil {
		return SEOOverview{}, err
	}
	if len(visibleIDs) == 0 {
		return result, tx.Commit()
	}
	if err := loadSEOOverviewCounters(ctx, tx, visibleIDs, bySite); err != nil {
		return SEOOverview{}, err
	}
	result.Recent, err = loadSEOOverviewActivity(ctx, tx, trendIDs)
	if err != nil {
		return SEOOverview{}, err
	}
	evidence, trend, err := loadSEOOverviewEvidence(ctx, tx, visibleIDs, trendIDs, firstDay, end)
	if err != nil {
		return SEOOverview{}, err
	}
	for id, row := range evidence {
		for key, value := range row {
			bySite[id][key] = value
		}
	}
	for _, id := range trendIDs {
		for key, count := range bySite[id] {
			result.Totals[key] += count
		}
	}
	position := make(map[string]int, len(result.Trend))
	for i, row := range result.Trend {
		position[row.Date] = i
	}
	for _, row := range trend {
		if i, ok := position[row.Date]; ok {
			result.Trend[i] = row
		}
	}
	return result, tx.Commit()
}

func loadSEOOverviewSites(ctx context.Context, tx *sql.Tx, accountID, siteID string, result *SEOOverview) (map[string]map[string]int64, []string, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.id, COALESCE(NULLIF(left(v.record->>'name',120),''),s.id), s.origin, s.status`+seoConsoleSiteQuery+` ORDER BY s.id`, accountID)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	bySite := make(map[string]map[string]int64)
	var visible, selection []string
	for rows.Next() {
		var site SEOOverviewSite
		if err := rows.Scan(&site.ID, &site.Name, &site.Origin, &site.Status); err != nil {
			return nil, nil, nil, err
		}
		site.Stats = seoOverviewStats()
		site.Stats["sites"] = 1
		bySite[site.ID] = site.Stats
		result.Sites = append(result.Sites, site)
		visible = append(visible, site.ID)
		if siteID == "" || siteID == site.ID {
			selection = append(selection, site.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	if siteID != "" && len(selection) == 0 {
		return nil, nil, nil, ErrSEOTaskNotFound
	}
	return bySite, visible, selection, nil
}

const seoOverviewTaskStatus = `CASE WHEN p.end_reason='cancelled' THEN 'cancelled'
 WHEN p.paused THEN 'paused' WHEN p.queued THEN 'queued' ELSE t.state END`

const seoOverviewCounterSQL = `WITH task_state AS (
 SELECT t.site_id, ` + seoOverviewTaskStatus + ` AS state
 FROM seo.tasks t LEFT JOIN public.tasks p ON p.id=t.shared_task_id AND p.task_domain='seo'
 WHERE t.site_id=ANY($1::text[])
), release_verified AS (
 SELECT o.site_id, o.action, e.operation_id IS NOT NULL AS verified
 FROM seo.release_operations o LEFT JOIN seo.release_execution_events e
 ON (e.site_id,e.operation_id,e.event)=(o.site_id,o.id,'verified') WHERE o.site_id=ANY($1::text[])
)
SELECT site_id, jsonb_build_object('tasks',count(*),'tasks_queued',count(*) FILTER (WHERE state='queued'),
 'tasks_running',count(*) FILTER (WHERE state='running'),'tasks_paused',count(*) FILTER (WHERE state='paused'),
 'tasks_completed',count(*) FILTER (WHERE state='completed'),'tasks_partial',count(*) FILTER (WHERE state='partial'),
 'tasks_failed',count(*) FILTER (WHERE state='failed'),'tasks_cancelled',count(*) FILTER (WHERE state='cancelled'))
FROM task_state GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('pages',count(*)) FROM seo.pages WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT a.site_id,jsonb_build_object('assets',count(*),'managed_assets',count(*) FILTER (WHERE a.managed_source<>''))
 FROM seo.page_assets a JOIN seo.cms_connections c ON (c.site_id,c.id)=(a.site_id,a.connection_id) AND c.is_current
 WHERE a.site_id=ANY($1::text[]) AND a.asset_state='published' GROUP BY a.site_id
UNION ALL SELECT site_id,jsonb_build_object('issues',count(*),'open_issues',count(*) FILTER (WHERE state='open'))
 FROM seo.issues WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('opportunities',count(*),'open_opportunities',count(*) FILTER (WHERE state IN ('new','planned')),
 'topics',count(*) FILTER (WHERE rule='topic')) FROM seo.optimization_opportunities WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('admitted_topics',count(*)) FROM seo.topic_admissions WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('proposals',count(*)) FROM seo.autonomous_content_runs WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('proposals',count(*)) FROM seo.change_proposals WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('proposals',count(*)) FROM seo.body_proposals WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('proposals',count(*)) FROM seo.page_enhancements WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('approvals',count(*),'pending_approvals',count(*) FILTER (WHERE status='pending'))
 FROM seo.approvals WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('approvals',count(*)) FROM seo.autonomous_approvals WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('reports',count(*)) FROM seo.reports WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('tool_invocations',count(*)) FROM seo.tool_invocations WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('image_assets',count(*)) FROM seo.image_assets WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('wordpress_connected',count(*)) FROM seo.cms_connections
 WHERE site_id=ANY($1::text[]) AND is_current AND status='verified' GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('wordpress_executions',count(*),
 'wordpress_recoveries',count(*) FILTER (WHERE operation='restore'))
 FROM seo.cms_executions WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('wordpress_releases',count(*) FILTER (WHERE action IN ('publish_owned_draft','update_published_post')),
 'wordpress_verified',count(*) FILTER (WHERE action IN ('publish_owned_draft','update_published_post') AND verified),
 'wordpress_drafts',count(*) FILTER (WHERE action='create_reviewed_draft'),
 'wordpress_recoveries',count(*) FILTER (WHERE action='restore_release_update')) FROM release_verified GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('template_objects',count(DISTINCT object_key))
 FROM seo.template_directory_objects WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT r.site_id,jsonb_build_object('template_deployments',count(*),
 'template_verified',count(verified.task_id),'template_recoveries',count(restored.task_id))
 FROM seo.template_file_releases r LEFT JOIN seo.template_file_release_events verified
 ON (verified.site_id,verified.task_id,verified.event)=(r.site_id,r.task_id,'verified')
 LEFT JOIN seo.template_file_release_events restored ON (restored.site_id,restored.task_id,restored.event)=(r.site_id,r.task_id,'restored')
 WHERE r.site_id=ANY($1::text[]) GROUP BY r.site_id
UNION ALL SELECT r.site_id,jsonb_build_object('template_deployments',count(*) FILTER (WHERE r.action='apply'),
 'template_verified',count(*) FILTER (WHERE r.action='apply' AND e.operation_id IS NOT NULL),
 'template_recoveries',count(*) FILTER (WHERE r.action='restore' AND e.operation_id IS NOT NULL))
 FROM seo.template_native_releases r LEFT JOIN seo.template_native_release_events e
 ON (e.site_id,e.operation_id,e.event)=(r.site_id,r.operation_id,CASE WHEN r.action='apply' THEN 'verified' ELSE 'restored' END)
 WHERE r.site_id=ANY($1::text[]) GROUP BY r.site_id
UNION ALL SELECT site_id,jsonb_build_object('monitors',count(*)) FROM seo.release_monitor_schedules WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('monitor_runs',count(*)) FROM seo.release_monitor_runs WHERE site_id=ANY($1::text[]) GROUP BY site_id
UNION ALL SELECT site_id,jsonb_build_object('monitor_observations',count(*)) FROM seo.release_monitor_observations WHERE site_id=ANY($1::text[]) GROUP BY site_id`

func loadSEOOverviewCounters(ctx context.Context, tx *sql.Tx, ids []string, bySite map[string]map[string]int64) error {
	rows, err := tx.QueryContext(ctx, seoOverviewCounterSQL, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var stats map[string]int64
		if err := json.Unmarshal(raw, &stats); err != nil {
			return err
		}
		for key, value := range stats {
			bySite[id][key] += value
		}
	}
	return rows.Err()
}

const seoOverviewActivitySQL = `WITH tasks AS (
 SELECT t.site_id,t.id,t.id AS task_id,
    CASE WHEN t.kind IN ('page_sync','gsc_sync','market_sync') OR EXISTS (
      SELECT 1 FROM seo.search_sync_plans s WHERE (s.site_id,s.task_id)=(t.site_id,t.id) AND s.standalone
      AND NOT EXISTS (SELECT 1 FROM seo.topic_research_runs r WHERE (r.site_id,r.task_id)=(s.site_id,s.task_id))
    ) THEN 'sync' ELSE 'task' END AS kind,
    COALESCE(NULLIF(left(t.record->>'goal',220),''),t.kind) AS label,
    ` + seoOverviewTaskStatus + ` AS status,t.updated_at AS at
 FROM seo.tasks t LEFT JOIN public.tasks p ON p.id=t.shared_task_id AND p.task_domain='seo'
 WHERE t.site_id=ANY($1::text[]) ORDER BY t.updated_at DESC,t.id DESC LIMIT $2
), release_candidates AS (
 SELECT o.site_id,o.id,o.task_id,o.target_path,o.issued_at FROM seo.release_operations o
 WHERE o.site_id=ANY($1::text[]) ORDER BY o.issued_at DESC,o.id DESC LIMIT $2
), releases AS (
 SELECT o.site_id,o.id::text,o.task_id,'release',o.target_path,COALESCE(e.event,'reserved'),o.issued_at
 FROM release_candidates o LEFT JOIN LATERAL (
   SELECT event FROM seo.release_execution_events WHERE (site_id,operation_id)=(o.site_id,o.id)
   ORDER BY CASE event WHEN 'restored' THEN 9 WHEN 'verified' THEN 8 WHEN 'conflict' THEN 7 WHEN 'revoked' THEN 6
      WHEN 'denied' THEN 5 WHEN 'not_executed' THEN 4 WHEN 'readback_pending' THEN 3
      WHEN 'delivery_unknown' THEN 2 WHEN 'dispatch' THEN 1 ELSE 0 END DESC LIMIT 1
 ) e ON true
), executions AS (
 SELECT site_id,id::text,'' AS task_id,'wordpress_execution',left(source_path,220),status,created_at
 FROM seo.cms_executions WHERE site_id=ANY($1::text[]) ORDER BY created_at DESC,id DESC LIMIT $2
), template_file_candidates AS (
 SELECT site_id,task_id,operation_id,created_at FROM seo.template_file_releases
 WHERE site_id=ANY($1::text[]) ORDER BY created_at DESC,operation_id DESC LIMIT $2
), template_files AS (
 SELECT o.site_id,o.operation_id::text,o.task_id,'template','主题文件部署',COALESCE(d.state,e.event,'reserved'),o.created_at
 FROM template_file_candidates o
 LEFT JOIN seo.template_dispatches d ON (d.site_id,d.operation_id,d.action)=(o.site_id,o.operation_id,'apply')
 LEFT JOIN LATERAL (
   SELECT event FROM seo.template_file_release_events WHERE (site_id,task_id)=(o.site_id,o.task_id)
   ORDER BY observed_at DESC,event DESC LIMIT 1
 ) e ON true
), template_native_candidates AS (
 SELECT site_id,task_id,operation_id,action,created_at FROM seo.template_native_releases
 WHERE site_id=ANY($1::text[]) ORDER BY created_at DESC,operation_id DESC LIMIT $2
), template_native AS (
 SELECT o.site_id,o.operation_id::text,o.task_id,'template',CASE WHEN o.action='restore' THEN '模板恢复' ELSE '模板部署' END,
    COALESCE(d.state,e.event,'reserved'),o.created_at
 FROM template_native_candidates o
 LEFT JOIN seo.template_dispatches d ON (d.site_id,d.operation_id,d.action)=(o.site_id,o.operation_id,o.action)
 LEFT JOIN LATERAL (
   SELECT event FROM seo.template_native_release_events WHERE (site_id,operation_id)=(o.site_id,o.operation_id)
   ORDER BY observed_at DESC,event DESC LIMIT 1
 ) e ON true
)
SELECT * FROM (
 SELECT * FROM tasks UNION ALL SELECT * FROM releases UNION ALL SELECT * FROM executions
 UNION ALL SELECT * FROM template_files UNION ALL SELECT * FROM template_native
) AS activity ORDER BY at DESC,id DESC,kind DESC LIMIT $2`

func loadSEOOverviewActivity(ctx context.Context, tx *sql.Tx, ids []string) ([]SEOOverviewEvent, error) {
	rows, err := tx.QueryContext(ctx, seoOverviewActivitySQL, ids, 20)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []SEOOverviewEvent{}
	for rows.Next() {
		var event SEOOverviewEvent
		if err := rows.Scan(&event.SiteID, &event.ID, &event.TaskID, &event.Kind, &event.Label, &event.Status, &event.At); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}
