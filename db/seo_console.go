package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type SEOConsoleSite struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Origin         string   `json:"origin"`
	Status         string   `json:"status"`
	ProfileVersion int      `json:"profile_version"`
	Paths          []string `json:"paths"`
}

type seoRowScanner interface{ Scan(...any) error }

const seoConsoleSiteColumns = `s.id, COALESCE(NULLIF(left(v.record->>'name',120),''), s.id), s.origin, s.status,
s.current_profile_version, COALESCE(v.record->'pages', '["/"]')`

const seoConsoleSiteQuery = ` FROM seo.sites s
JOIN seo.site_profile_versions v ON v.site_id=s.id AND v.version=s.current_profile_version
WHERE (NULLIF($1,'')::uuid IS NULL OR EXISTS (
   SELECT 1 FROM seo.site_memberships m JOIN seo.accounts a ON a.id=m.account_id
   WHERE m.site_id=s.id AND m.account_id=NULLIF($1,'')::uuid AND m.revoked_at IS NULL AND a.status='active'
))`

func scanSEOConsoleSite(row seoRowScanner) (SEOConsoleSite, error) {
	var site SEOConsoleSite
	var paths []byte
	if err := row.Scan(&site.ID, &site.Name, &site.Origin, &site.Status, &site.ProfileVersion, &paths); err != nil {
		return site, err
	}
	if json.Unmarshal(paths, &site.Paths) != nil || !validSEOSitePaths(site.Paths) || len(site.Paths) == 0 {
		site.Paths = []string{}
	}
	return site, nil
}

// SEOConsoleSites lists the approved sites visible to an operator (empty
// account ID) or to a current site member.
func (d *DB) SEOConsoleSites(ctx context.Context, accountID string) ([]SEOConsoleSite, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+seoConsoleSiteColumns+seoConsoleSiteQuery+` ORDER BY s.id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SEOConsoleSite{}
	for rows.Next() {
		site, err := scanSEOConsoleSite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, site)
	}
	return out, rows.Err()
}

func (d *DB) SEOConsoleSite(ctx context.Context, id, accountID string) (SEOConsoleSite, error) {
	return readSEOConsoleSite(ctx, d, id, accountID)
}

func readSEOConsoleSite(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id, accountID string) (SEOConsoleSite, error) {
	site, err := scanSEOConsoleSite(q.QueryRowContext(ctx,
		`SELECT `+seoConsoleSiteColumns+seoConsoleSiteQuery+` AND s.id=$2`, accountID, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSEOTaskNotFound
	}
	return site, err
}

type SEOConsoleRow struct {
	ID     string     `json:"id"`
	Label  string     `json:"label"`
	State  string     `json:"state"`
	Detail string     `json:"detail"`
	At     *time.Time `json:"at,omitempty"`
}

// The query is chosen from the fixed views below. Every source is filtered
// by site and projects just the fields needed by the console.
var seoConsoleQueries = map[string]string{
	"summary": `SELECT 'tasks', 'Site tasks', '', count(*)::text, NULL::timestamptz FROM seo.tasks WHERE site_id=$1
UNION ALL SELECT 'pages','Captured pages','',count(*)::text,NULL::timestamptz FROM seo.pages WHERE site_id=$1
UNION ALL SELECT 'issues','Open issues','',count(*)::text,NULL::timestamptz FROM seo.issues WHERE site_id=$1 AND state='open'
UNION ALL SELECT 'reports','Reports','',count(*)::text,NULL::timestamptz FROM seo.reports WHERE site_id=$1`,
	"tasks": `SELECT t.id, COALESCE(NULLIF(left(t.record->>'goal',220),''),t.kind),
CASE WHEN p.paused THEN 'paused' WHEN p.queued THEN 'queued' ELSE t.state END,
CASE WHEN p.id IS NULL THEN 'historical' ELSE 'shared' END, t.updated_at
FROM seo.tasks t LEFT JOIN public.tasks p ON p.id=t.shared_task_id AND p.task_domain='seo'
WHERE t.site_id=$1`,
	"findings": `SELECT i.id, i.rule_key, i.state, left(COALESCE(p.url_key,i.subject),320), i.first_seen_at
FROM seo.issues i JOIN seo.pages p ON p.site_id=i.site_id AND p.id=i.page_id WHERE i.site_id=$1
UNION ALL SELECT id,rule,state,'Search opportunity',first_seen_at FROM seo.optimization_opportunities WHERE site_id=$1`,
	"traffic": `SELECT id, property, 'saved', start_date || ' – ' || end_date, created_at
FROM seo.gsc_versions WHERE site_id=$1`,
	"models": `SELECT id, 'Profile ' || dispatched_profile_id::text || ' · ' || dispatched_profile_revision::text, state,
concat_ws(' / ', record->'plan_result'->>'input_tokens', record->'plan_result'->>'output_tokens'), updated_at
FROM seo.tasks WHERE site_id=$1 AND dispatched_profile_id IS NOT NULL AND record ? 'plan_result'`,
	"commands": `SELECT id, COALESCE(record->>'tool_key',record->>'tool','SEO tool'),
COALESCE(record->>'status','recorded'),task_id,started_at FROM seo.tool_invocations WHERE site_id=$1
UNION ALL SELECT id::text,'WordPress ' || operation,status,source_path,created_at FROM seo.cms_executions WHERE site_id=$1`,
	"wordpress-executions": `SELECT id::text, 'WordPress ' || operation,status,source_path,created_at FROM seo.cms_executions WHERE site_id=$1`,
	"assets":               `SELECT id, url_key, 'captured', COALESCE(latest_version_id,''),captured_at FROM seo.pages WHERE site_id=$1`,
	"sync": `SELECT t.id, t.kind, t.state, '', t.updated_at
FROM seo.tasks t WHERE t.site_id=$1 AND t.kind IN ('page_sync','gsc_sync','market_sync')`,
	"workspace": `SELECT id, 'SEO report', 'saved', latest_version::text,created_at FROM seo.reports WHERE site_id=$1
UNION ALL SELECT id, 'Content proposal', mode, latest_revision::text,created_at FROM seo.body_proposals WHERE site_id=$1
UNION ALL SELECT id, 'On-page proposal', 'saved', latest_revision::text,created_at FROM seo.page_enhancements WHERE site_id=$1`,
	"approvals": `SELECT id::text, proposal_type, status, proposal_id || ' · ' || proposal_revision::text, created_at
FROM seo.approvals WHERE site_id=$1`,
	"cms": `SELECT c.id::text, c.canonical_origin, c.status, c.revision::text, p.verified_at
FROM seo.cms_connections c JOIN seo.cms_capabilities p
ON p.site_id=c.site_id AND p.connection_id=c.id AND p.revision=c.revision WHERE c.site_id=$1 AND c.is_current`,
}

func (d *DB) SEOConsoleRows(ctx context.Context, site, accountID, kind string) ([]SEOConsoleRow, error) {
	query, ok := seoConsoleQueries[kind]
	if !ok {
		return nil, ErrSEOTaskNotFound
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := readSEOConsoleSite(ctx, tx, site, accountID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, left(label,320), left(state,80), left(detail,320), at
FROM (`+query+`) AS view_rows(id,label,state,detail,at)
ORDER BY at DESC NULLS LAST,id DESC LIMIT 50`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SEOConsoleRow{}
	for rows.Next() {
		var row SEOConsoleRow
		if err := rows.Scan(&row.ID, &row.Label, &row.State, &row.Detail, &row.At); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, tx.Commit()
}
