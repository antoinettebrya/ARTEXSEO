package db

import (
	"context"
	"encoding/json"
	"time"
)

func (d *DB) SEOWorkflowPageSignals(ctx context.Context, site string, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
  'path',scope.path,'version_id',v.id,'captured_at',v.created_at,
  'http_status',v.record->'response_status',
  'title',left(v.record#>>'{content,metadata,title}',100),
  'robots',left(v.record#>>'{content,metadata,robots}',60),
  'canonical_on_path',CASE WHEN v.record#>>'{content,metadata,canonical}' IS NOT NULL
    THEN v.record#>>'{content,metadata,canonical}'=$2||scope.path END
)) ORDER BY scope.position),'[]'::jsonb)
FROM unnest($3::text[]) WITH ORDINALITY AS scope(path,position)
JOIN LATERAL (
    SELECT version.id, version.created_at, version.record FROM seo.pages page JOIN seo.page_versions version
    ON (version.site_id,version.page_id)=(page.site_id,page.id)
    WHERE page.site_id=$1 AND page.url_key IN (scope.path,$2||scope.path) AND version.created_at<=$4
    ORDER BY version.created_at DESC,version.id DESC LIMIT 1
) v ON true`, site, scope.Origin, scope.Paths, cutoff).Scan(&evidence)
	return evidence, err
}

const workflowGSC = `WITH selected AS (
    SELECT v.id,v.start_date,v.end_date FROM seo.gsc_versions v
    JOIN seo.gsc_connections c ON c.site_id=v.site_id AND c.property=v.property AND c.status='connected'
    WHERE v.site_id=$1 AND v.created_at<=$4 ORDER BY v.created_at DESC,v.id DESC LIMIT 1
), scoped_queries AS (
    SELECT v.id AS version_id,v.start_date,v.end_date,r.page,left(r.query,120) AS query,
           sum(r.clicks) AS clicks,sum(r.impressions) AS impressions,
           round((sum(r.position*r.impressions)/sum(r.impressions))::numeric,2) AS position
    FROM selected v JOIN seo.gsc_rows r ON r.site_id=$1 AND r.version_id=v.id
    JOIN unnest($3::text[]) AS scope(path) ON r.page=$2||scope.path
    WHERE r.query<>'' AND char_length(r.query)<=120
    GROUP BY v.id,v.start_date,v.end_date,r.page,r.query
    ORDER BY impressions DESC,r.page,r.query LIMIT 8
)`

func (d *DB) SEOWorkflowSearchConsole(ctx context.Context, site string, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, workflowGSC+`
SELECT COALESCE(jsonb_agg(q ORDER BY q.impressions DESC,q.page,q.query),'[]'::jsonb) FROM scoped_queries q`,
		site, scope.Origin, scope.Paths, cutoff).Scan(&evidence)
	return evidence, err
}

// Only archived keyword observations for queries observed on the permitted
// paths enter the prompt. No provider credentials or live paid calls are used.
func (d *DB) SEOWorkflowKeywordMetrics(ctx context.Context, site string, profileVersion int, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, workflowGSC+`, approved_versions AS (
    SELECT v.id,v.observed_at,v.record FROM seo.market_versions v JOIN seo.market_attempts a
      ON (a.site_id,a.id,a.account_scope)=(v.site_id,v.attempt_id,v.account_scope) AND a.state='succeeded'
    JOIN seo.market_runs r ON (r.site_id,r.task_id,r.account_scope,r.connection_revision)=
      (a.site_id,a.task_id,a.account_scope,a.connection_revision)
    JOIN seo.market_configs config ON (config.site_id,config.revision)=(r.site_id,r.config_revision)
      AND config.profile_revision=$5 AND config.record->>'origin'=$2
    JOIN LATERAL (SELECT connection_revision,status FROM seo.market_connections
        WHERE account_scope=r.account_scope ORDER BY checked_at DESC,connection_revision DESC LIMIT 1) con
      ON con.connection_revision=r.connection_revision AND con.status='verified'
    WHERE v.site_id=$1 AND v.kind='keyword_metrics' AND v.observed_at<=$4
      AND EXISTS (SELECT 1 FROM scoped_queries)
    ORDER BY v.observed_at DESC,v.id DESC LIMIT 16
), terms AS (
    SELECT DISTINCT ON (lower(btrim(item.value->>'normalized_keyword')))
           v.id as version_id,v.observed_at,left(item.value->>'normalized_keyword',120) AS keyword,
           item.value->'search_volume' AS search_volume,
           ARRAY(SELECT DISTINCT q.page FROM scoped_queries q
                 WHERE lower(btrim(q.query))=lower(btrim(item.value->>'normalized_keyword')) ORDER BY q.page) AS pages
    FROM approved_versions v CROSS JOIN LATERAL jsonb_array_elements(
        CASE WHEN jsonb_typeof(v.record->'data')='array' THEN v.record->'data' ELSE '[]'::jsonb END) AS item(value)
    WHERE jsonb_typeof(item.value->'search_volume')='number'
      AND EXISTS (SELECT 1 FROM scoped_queries q WHERE lower(btrim(q.query))=lower(btrim(item.value->>'normalized_keyword')))
    ORDER BY lower(btrim(item.value->>'normalized_keyword')),v.observed_at DESC,v.id DESC LIMIT 8
)
SELECT COALESCE(jsonb_agg(terms ORDER BY keyword),'[]'::jsonb) FROM terms`,
		site, scope.Origin, scope.Paths, cutoff, profileVersion).Scan(&evidence)
	return evidence, err
}
