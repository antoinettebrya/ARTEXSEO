package db

import (
	"context"
	"time"
)

// SEORoutineLastRun reads durable admission times for routine task classes.
// The scheduler gives the least recently served eligible class the first
// attempt on a site. This survives process restarts and does not reserve a lease.
func (d *DB) SEORoutineLastRun(ctx context.Context, sites []string) (map[string]map[string]time.Time, error) {
	rows, err := d.QueryContext(ctx, `SELECT site_id,kind,max(started) FROM (
 SELECT site_id,CASE WHEN kind='template' THEN 'template' ELSE 'catalog' END AS kind,created_at AS started FROM seo.page_catalog_runs WHERE site_id=ANY($1::text[])
 UNION ALL SELECT r.site_id,'template_implementation',t.created_at
 FROM seo.template_implementation_runs r JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
 WHERE r.site_id=ANY($1::text[])
 UNION ALL SELECT site_id,'update',created_at FROM seo.page_update_admissions WHERE site_id=ANY($1::text[])
 UNION ALL SELECT site_id,'topic',created_at FROM seo.topic_admissions WHERE site_id=ANY($1::text[])
 UNION ALL SELECT site_id,'discover',created_at FROM seo.topic_research_runs WHERE site_id=ANY($1::text[])
 UNION ALL SELECT p.site_id,'search',t.created_at FROM seo.search_sync_plans p JOIN seo.tasks t ON (t.site_id,t.id)=(p.site_id,p.task_id)
 WHERE p.site_id=ANY($1::text[]) AND p.standalone
 AND NOT EXISTS(SELECT 1 FROM seo.topic_research_runs d WHERE (d.site_id,d.task_id)=(p.site_id,p.task_id))
) attempts GROUP BY site_id,kind`, sites)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]map[string]time.Time)
	for rows.Next() {
		var site, kind string
		var when time.Time
		if err := rows.Scan(&site, &kind, &when); err != nil {
			return nil, err
		}
		if out[site] == nil {
			out[site] = make(map[string]time.Time)
		}
		out[site][kind] = when
	}
	return out, rows.Err()
}
