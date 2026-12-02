package db

import (
	"context"
	"encoding/json"
	"time"
)

func (d *DB) SEOWorkflowSERP(ctx context.Context, site string, profileVersion int, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, workflowGSC+workflowMarketVersions+`, results AS (
    SELECT DISTINCT ON (lower(btrim(v.record->>'query')))
        v.id AS version_id,v.observed_at,v.record->>'query' AS query,
        v.record#>>'{market,serp_language_code}' AS language,
        v.record#>>'{market,serp_device}' AS device,
        v.record#>'{data,counts}' AS result_types,
        (SELECT COALESCE(jsonb_agg(candidate ORDER BY position),'[]'::jsonb) FROM (
            SELECT n AS position,left(item->>'domain',253) AS domain,left(item->>'title',100) AS title
            FROM jsonb_array_elements(CASE WHEN jsonb_typeof(v.record#>'{data,items}')='array'
                THEN v.record#>'{data,items}' ELSE '[]'::jsonb END) WITH ORDINALITY AS i(item,n)
            WHERE item->>'type'='organic' AND item->>'domain' ~ '^[A-Za-z0-9.-]+$'
              AND lower(item->>'domain')<>lower(split_part($2,'://',2))
            ORDER BY n LIMIT 3
        ) candidate) AS competitors,
        ARRAY(SELECT DISTINCT q.page FROM scoped_queries q
          WHERE lower(btrim(q.query))=lower(btrim(v.record->>'query')) ORDER BY q.page) AS pages
    FROM approved_versions v WHERE jsonb_typeof(v.record#>'{data,counts}')='object'
      AND EXISTS(SELECT 1 FROM scoped_queries q WHERE lower(btrim(q.query))=lower(btrim(v.record->>'query')))
    ORDER BY lower(btrim(v.record->>'query')),v.observed_at DESC,v.id DESC LIMIT 4
)
SELECT COALESCE(jsonb_agg(results ORDER BY observed_at DESC,version_id),'[]'::jsonb) FROM results`,
		site, scope.Origin, scope.Paths, cutoff, profileVersion, "serp").Scan(&evidence)
	return evidence, err
}

// Project captured fields and coverage, without sending page bodies, DOM
// locators or media URLs to the model.
func (d *DB) SEOWorkflowEditorial(ctx context.Context, site string, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
    'path',scope.path,'version_id',v.id,'captured_at',v.created_at,
    'content_status',v.record#>>'{content,status}',
    'title',left(COALESCE(v.record#>>'{signals,title}',v.record#>>'{content,metadata,title}'),120),
    'description',left(COALESCE(v.record#>>'{signals,description}',v.record#>>'{content,metadata,description}'),180),
    'h1',left(v.record#>>'{signals,heading}',120),
    'image_count',CASE WHEN jsonb_typeof(v.record#>'{content,elements,images}')='array'
        THEN jsonb_array_length(v.record#>'{content,elements,images}') END,
    'image_capture_status',v.record#>>'{content,elements,status}'
)) ORDER BY scope.position),'[]'::jsonb) `+workflowPagesAt+`
WHERE v.record->>'response_status'='200'`, site, scope.Origin, scope.Paths, cutoff).Scan(&evidence)
	return evidence, err
}

// Each candidate edge uses two approved page versions. Outgoing paths are
// projected only from complete captures and only against the same scope.
func (d *DB) SEOWorkflowLinks(ctx context.Context, site string, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, `WITH captures AS (
    SELECT scope.path,scope.position,v.id,v.created_at,v.record `+workflowPagesAt+`
    WHERE v.record->>'response_status'='200' AND v.record#>>'{content,status}'='complete'
      AND v.record#>'{content,truncated}'='false'::jsonb
      AND jsonb_typeof(v.record#>'{content,links}')='array'
      AND COALESCE(v.record#>>'{signals,canonical}','') IN ('',$2||scope.path)
), edges AS (
    SELECT source.path,source.id AS version_id,source.created_at AS captured_at,
        left(COALESCE(source.record#>>'{signals,title}',source.record#>>'{content,metadata,title}'),100) AS title,
        ARRAY(
            SELECT DISTINCT destination.path
            FROM jsonb_array_elements(source.record#>'{content,links}') link
            JOIN captures destination
              ON $2||destination.path IN (link#>>'{location,address,page}',split_part(link->>'url','#',1))
            ORDER BY destination.path
        ) AS outgoing_paths
    FROM captures source
)
SELECT COALESCE(jsonb_agg(edges ORDER BY path),'[]'::jsonb) FROM edges`, site, scope.Origin, scope.Paths, cutoff).Scan(&evidence)
	return evidence, err
}

// Read the verified Bridge ledger from the enrolled site. This projection
// cannot load credentials or open a connector.
func (d *DB) SEOWorkflowWordPress(ctx context.Context, site string, scope SEOTaskScope, cutoff time.Time) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := d.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
    'path',scope.path,'connection_revision',c.revision,'profile_hash',caps.profile_hash,
    'verified_at',caps.verified_at,'revisions',caps.profile#>'{identity,revisions}',
    'mapping_status',CASE WHEN obj.matches>1 THEN 'ambiguous' WHEN obj.matches IS NULL THEN 'missing'
        WHEN version.remote_version IS NULL THEN 'mapped_without_version' ELSE 'recorded_version' END,
    'object_type',CASE WHEN obj.matches=1 THEN obj.object_type END,
    'object_id',CASE WHEN obj.matches=1 THEN obj.remote_object_id::text END,
    'remote_version',version.remote_version,'remote_revision_id',version.remote_revision_id::text,
    'observed_at',version.observed_at
)) ORDER BY scope.position),'[]'::jsonb)
FROM seo.cms_connections c JOIN seo.cms_capabilities caps
  ON (caps.site_id,caps.connection_id,caps.revision)=(c.site_id,c.id,c.revision)
CROSS JOIN unnest($3::text[]) WITH ORDINALITY AS scope(path,position)
LEFT JOIN LATERAL (
    SELECT object_type,remote_object_id,count(*) OVER() AS matches FROM seo.cms_objects
    WHERE site_id=c.site_id AND connection_id=c.id AND remote_identity=c.remote_identity
      AND source_path=scope.path AND object_type IN ('post','page') AND created_at<=$4
    ORDER BY object_type,remote_object_id LIMIT 1
) obj ON true
LEFT JOIN LATERAL (
    SELECT remote_version,remote_revision_id,observed_at FROM seo.cms_object_versions
    WHERE site_id=c.site_id AND connection_id=c.id AND object_type=obj.object_type
      AND remote_object_id=obj.remote_object_id AND observed_at<=$4 AND obj.matches=1
    ORDER BY observed_at DESC,remote_version LIMIT 1
) version ON true
WHERE c.site_id=$1 AND c.canonical_origin=$2 AND c.is_current AND c.bridge_v2
  AND c.status='verified' AND caps.verified_at<=$4`, site, scope.Origin, scope.Paths, cutoff).Scan(&evidence)
	return evidence, err
}
