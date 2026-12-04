package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/searchsync"
)

const seoOverviewCurrentSources = `
SELECT DISTINCT ON (site_id,source) site_id,source,revision,owner_id,membership_revision,enabled,interval_hours,settings
FROM seo.search_source_versions WHERE site_id=ANY($1::text[])
ORDER BY site_id,source,revision DESC`

func loadSEOOverviewEvidence(ctx context.Context, tx *sql.Tx, visibleIDs, trendIDs []string, firstDay, end time.Time) (map[string]map[string]int64, []SEOOverviewDay, error) {
	counts := make(map[string]map[string]int64, len(visibleIDs))
	for _, id := range visibleIDs {
		counts[id] = make(map[string]int64)
	}
	if len(visibleIDs) == 0 {
		return counts, nil, nil
	}
	trending := make(map[string]bool, len(trendIDs))
	for _, id := range trendIDs {
		trending[id] = true
	}
	days := make(map[string]*SEOOverviewDay)
	dayFor := func(date string) *SEOOverviewDay {
		if days[date] == nil {
			days[date] = &SEOOverviewDay{Date: date}
		}
		return days[date]
	}
	if err := loadSEOOverviewSearchCounts(ctx, tx, visibleIDs, counts); err != nil {
		return nil, nil, err
	}
	if err := loadSEOOverviewLLM(ctx, tx, visibleIDs, firstDay, end, counts, trending, dayFor); err != nil {
		return nil, nil, err
	}
	if err := loadSEOOverviewGSC(ctx, tx, visibleIDs, firstDay, end, counts, trending, dayFor); err != nil {
		return nil, nil, err
	}
	series := make([]SEOOverviewDay, 0, len(days))
	for date := firstDay; date.Before(end); date = date.AddDate(0, 0, 1) {
		if day := days[date.Format(time.DateOnly)]; day != nil {
			series = append(series, *day)
		}
	}
	return counts, series, nil
}

func loadSEOOverviewSearchCounts(ctx context.Context, tx *sql.Tx, sites []string, counts map[string]map[string]int64) error {
	rows, err := tx.QueryContext(ctx, `WITH current_sources AS (`+seoOverviewCurrentSources+`), source_states AS (
 SELECT c.site_id,c.enabled,CASE
  WHEN NOT c.enabled THEN 'disabled'
  WHEN m.account_id IS NULL OR owner.id IS NULL THEN 'revoked'
  WHEN s.status<>'active' THEN 'paused'
  WHEN last.state IN ('ready','empty') AND saved.captured_at IS NULL THEN 'unverified'
  WHEN last.state IN ('ready','empty') AND saved.captured_at<transaction_timestamp()-make_interval(hours=>c.interval_hours) THEN 'stale'
  ELSE COALESCE(last.state,'unverified') END AS state
 FROM current_sources c JOIN seo.sites s ON s.id=c.site_id
 LEFT JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(c.site_id,c.owner_id,c.membership_revision)
   AND m.role='site_owner' AND m.revoked_at IS NULL
 LEFT JOIN seo.accounts owner ON owner.id=m.account_id AND owner.status='active'
 LEFT JOIN LATERAL (SELECT state FROM seo.search_sync_attempts a
   WHERE (a.site_id,a.source,a.revision)=(c.site_id,c.source,c.revision) ORDER BY a.started_at DESC,a.id DESC LIMIT 1) last ON true
 LEFT JOIN LATERAL (SELECT captured_at FROM seo.search_archive_versions a
   WHERE (a.site_id,a.source,a.revision)=(c.site_id,c.source,c.revision) ORDER BY a.captured_at DESC,a.id DESC LIMIT 1) saved ON true
), syncs AS (
 SELECT p.site_id,t.state,task.paused
 FROM seo.search_sync_plans p JOIN seo.tasks t ON (t.site_id,t.id)=(p.site_id,p.task_id)
 LEFT JOIN public.tasks task ON task.id=t.shared_task_id AND task.task_domain='seo'
 WHERE p.site_id=ANY($1::text[]) AND p.standalone
 AND NOT EXISTS (SELECT 1 FROM seo.topic_research_runs r WHERE (r.site_id,r.task_id)=(p.site_id,p.task_id))
), archives AS (
 SELECT site_id,source,kind,count(*)::bigint AS versions
 FROM seo.search_archive_versions WHERE site_id=ANY($1::text[])
 GROUP BY site_id,source,kind
)
SELECT site_id,key,count(*)::bigint FROM source_states
CROSS JOIN LATERAL (VALUES
 ('search_sources_configured',true),('search_sources_enabled',enabled),
 ('search_sources_ready',state IN ('ready','empty')),('search_sources_waiting',state IN ('dispatching','waiting')),
 ('search_sources_failed',state IN ('failed','unknown')),('search_sources_stale',state='stale'),
 ('search_sources_revoked',state='revoked'),('search_sources_paused',state='paused')) v(key,present)
WHERE present GROUP BY site_id,key
UNION ALL
SELECT site_id,key,count(*)::bigint FROM syncs
CROSS JOIN LATERAL (VALUES ('sync_tasks',true),('sync_tasks_active',state IN ('queued','running') AND NOT COALESCE(paused,false)),
 ('sync_tasks_paused',state IN ('queued','running') AND paused)) v(key,present)
WHERE present GROUP BY site_id,key
UNION ALL
SELECT site_id,key,sum(versions)::bigint FROM archives
CROSS JOIN LATERAL (VALUES ('search_archives',true),('gsc_archives',source='gsc'),
 ('page_archives',source='pages'),('market_archives',source='market'),
 ('market_keyword_archives',source='market' AND kind='keyword_metrics'),('market_serp_archives',source='market' AND kind='serp'),
 ('market_suggestion_archives',source='market' AND kind='keyword_suggestions')) v(key,present)
WHERE present GROUP BY site_id,key`, sites)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var site, key string
		var count int64
		if err := rows.Scan(&site, &key, &count); err != nil {
			return err
		}
		counts[site][key] = count
	}
	return rows.Err()
}

func loadSEOOverviewLLM(ctx context.Context, tx *sql.Tx, sites []string, firstDay, end time.Time, counts map[string]map[string]int64, trending map[string]bool, dayFor func(string) *SEOOverviewDay) error {
	// The shared recorder meters both SEO workflow and original Runtime calls
	// under the linked task ID. Stage output usage describes the same calls.
	rows, err := tx.QueryContext(ctx, `
SELECT t.site_id,(u.ts AT TIME ZONE 'UTC')::date::text,count(*)::bigint,
 sum(u.input_tokens),sum(u.output_tokens),sum(u.cache_read),sum(u.cache_write)
FROM seo.tasks t JOIN public.tasks p ON p.id=t.shared_task_id AND p.task_domain='seo'
JOIN public.llm_usage u ON u.task_id=p.id::text
WHERE t.site_id=ANY($1::text[]) AND u.ts>=$2 AND u.ts<$3
GROUP BY t.site_id,(u.ts AT TIME ZONE 'UTC')::date`, sites, firstDay, end)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var site, date string
		var calls, input, output, cacheRead, cacheWrite int64
		if err := rows.Scan(&site, &date, &calls, &input, &output, &cacheRead, &cacheWrite); err != nil {
			return err
		}
		totals := counts[site]
		totals["llm_calls"] += calls
		totals["llm_input_tokens"] += input
		totals["llm_output_tokens"] += output
		totals["llm_cache_read_tokens"] += cacheRead
		totals["llm_cache_write_tokens"] += cacheWrite
		if trending[site] {
			day := dayFor(date)
			day.InputTokens += input
			day.OutputTokens += output
			day.CacheReadTokens += cacheRead
			day.CacheWriteTokens += cacheWrite
		}
	}
	return rows.Err()
}

type seoOverviewGSCMetrics struct {
	clicks, impressions int64
	covered, reported   bool
}

type seoOverviewGSCDay struct {
	full     bool
	metrics  seoOverviewGSCMetrics
	assigned map[string]bool
}

func (d *seoOverviewGSCDay) record(path string, next seoOverviewGSCMetrics) {
	if d.full || path != "" && d.assigned[path] {
		return
	}
	if path == "" {
		d.full = true
	} else {
		if d.assigned == nil {
			d.assigned = make(map[string]bool)
		}
		d.assigned[path] = true
	}
	d.metrics.clicks += next.clicks
	d.metrics.impressions += next.impressions
	d.metrics.covered = d.metrics.covered || next.covered
	d.metrics.reported = d.metrics.reported || next.reported
}

func loadSEOOverviewGSC(ctx context.Context, tx *sql.Tx, sites []string, firstDay, end time.Time, counts map[string]map[string]int64, trending map[string]bool, dayFor func(string) *SEOOverviewDay) error {
	// Select one successful archive for each day and exact request scope before
	// expanding URL rows. Property-scope archives take precedence over subsets.
	rows, err := tx.QueryContext(ctx, `WITH current_sources AS (`+seoOverviewCurrentSources+`), archive_days AS (
 SELECT a.site_id,a.id,a.captured_at,day->>'day' AS date,day->>'state' AS state,
  COALESCE(NULLIF(a.requested->'paths','null'::jsonb),'[]'::jsonb) AS paths
 FROM seo.search_archive_versions a JOIN current_sources c ON (a.site_id,a.source,a.revision)=(c.site_id,c.source,c.revision)
 JOIN seo.sites s ON s.id=a.site_id AND s.origin=a.requested->>'origin'
 JOIN seo.site_memberships m ON (m.site_id,m.account_id,m.revision)=(c.site_id,c.owner_id,c.membership_revision)
   AND m.role='site_owner' AND m.revoked_at IS NULL
 JOIN seo.accounts owner ON owner.id=m.account_id AND owner.status='active'
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(a.version->'coverage')='array' THEN a.version->'coverage' ELSE '[]'::jsonb END) day
 WHERE a.site_id=ANY($1::text[]) AND a.source='gsc' AND a.kind='search_analytics' AND c.enabled
   AND a.version->>'property'=c.settings->>'property' AND a.version->>'url_aggregation'='byPage'
   AND a.version->'complete'='true'::jsonb AND COALESCE(a.version->>'first_incomplete_date','')=''
   AND a.requested->>'end_date'>=$2 AND a.requested->>'start_date'<$3
   AND day->>'day'>=$2 AND day->>'day'<$3 AND day->>'day'>=a.requested->>'start_date' AND day->>'day'<=a.requested->>'end_date'
   AND day->>'state' IN ('final','empty')
), latest_scope AS (
 SELECT DISTINCT ON (site_id,date,paths) * FROM archive_days ORDER BY site_id,date,paths,captured_at DESC,id DESC
), selected_archive AS (
 SELECT d.site_id,d.id,jsonb_agg(jsonb_build_object('day',d.date,'state',d.state)) AS days
 FROM latest_scope d WHERE d.paths='[]'::jsonb OR NOT EXISTS (
  SELECT 1 FROM latest_scope full_scope WHERE (full_scope.site_id,full_scope.date)=(d.site_id,d.date) AND full_scope.paths='[]'::jsonb)
 GROUP BY d.site_id,d.id
)
SELECT a.site_id,a.requested->>'origin',COALESCE(NULLIF(a.requested->'paths','null'::jsonb),'[]'::jsonb),
 s.days,COALESCE(NULLIF(a.version->'url_rows','null'::jsonb),'[]'::jsonb)
FROM selected_archive s JOIN seo.search_archive_versions a ON (a.site_id,a.id)=(s.site_id,s.id)
WHERE a.site_id=ANY($1::text[]) ORDER BY a.site_id,a.captured_at DESC,a.id DESC`, sites, firstDay.Format(time.DateOnly), end.Format(time.DateOnly))
	if err != nil {
		return err
	}
	defer rows.Close()
	results := make(map[string]*seoOverviewGSCDay)
	var currentSite string
	for rows.Next() {
		var site, origin string
		var rawPaths, rawDays, rawRows []byte
		if err := rows.Scan(&site, &origin, &rawPaths, &rawDays, &rawRows); err != nil {
			return err
		}
		if currentSite != "" && currentSite != site {
			addSEOOverviewGSCSite(results, counts[currentSite], trending[currentSite], dayFor)
			clear(results)
		}
		currentSite = site
		if err := addSEOOverviewGSCArchive(results, origin, rawPaths, rawDays, rawRows); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if currentSite != "" {
		addSEOOverviewGSCSite(results, counts[currentSite], trending[currentSite], dayFor)
	}
	return nil
}

func addSEOOverviewGSCSite(results map[string]*seoOverviewGSCDay, totals map[string]int64, trending bool, dayFor func(string) *SEOOverviewDay) {
	for date, result := range results {
		if !result.metrics.covered {
			continue
		}
		totals["gsc_clicks"] += result.metrics.clicks
		totals["gsc_impressions"] += result.metrics.impressions
		totals["gsc_covered_days"]++
		if result.metrics.reported {
			totals["gsc_reported_days"]++
		}
		if trending {
			day := dayFor(date)
			day.Clicks += result.metrics.clicks
			day.Impressions += result.metrics.impressions
			day.GSCCoveredSites++
			if result.metrics.reported {
				day.GSCReportedSites++
			}
			if result.full {
				day.GSCCompleteSites++
			}
		}
	}
}

func addSEOOverviewGSCArchive(out map[string]*seoOverviewGSCDay, origin string, rawPaths, rawDays, rawRows []byte) error {
	var paths []string
	var days []searchsync.GSCDay
	var pageRows []searchsync.GSCRow
	if err := json.Unmarshal(rawPaths, &paths); err != nil {
		return err
	}
	if err := json.Unmarshal(rawDays, &days); err != nil {
		return err
	}
	if err := json.Unmarshal(rawRows, &pageRows); err != nil {
		return err
	}
	scope := make(map[string]bool, len(paths))
	for _, path := range paths {
		decoded, err := url.PathUnescape(path)
		if err != nil {
			return err
		}
		scope[decoded] = true
	}
	metrics := make(map[string]map[string]seoOverviewGSCMetrics, len(days))
	for _, day := range days {
		metrics[day.Day] = make(map[string]seoOverviewGSCMetrics)
	}
	base, err := url.Parse(origin)
	if err != nil {
		return err
	}
	for _, row := range pageRows {
		day := metrics[row.Day]
		if day == nil || row.Impressions <= 0 || row.Clicks < 0 || row.Clicks > row.Impressions {
			continue
		}
		page, err := url.Parse(row.Page)
		if err != nil || page.Scheme != base.Scheme || !strings.EqualFold(page.Host, base.Host) || page.User != nil || page.RawQuery != "" || page.Fragment != "" {
			continue
		}
		path := page.Path
		if len(scope) == 0 {
			path = ""
		} else {
			if path == "" {
				path = "/"
			}
			if !scope[path] {
				continue
			}
		}
		m := day[path]
		m.clicks += row.Clicks
		m.impressions += row.Impressions
		m.reported = true
		day[path] = m
	}
	for _, day := range days {
		values := metrics[day.Day]
		// A final day with query rows only has no URL metric to report.
		covered := day.State == searchsync.GSCEmpty || len(values) != 0
		if out[day.Day] == nil {
			out[day.Day] = &seoOverviewGSCDay{}
		}
		result := out[day.Day]
		if len(scope) == 0 {
			m := values[""]
			m.covered = covered
			result.record("", m)
		} else {
			for path := range scope {
				m := values[path]
				m.covered = covered
				result.record(path, m)
			}
		}
	}
	return nil
}
