CREATE TABLE seo.page_search_observations (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    connection_id UUID NOT NULL,
    remote_identity TEXT NOT NULL,
    object_type TEXT NOT NULL,
    object_id BIGINT NOT NULL,
    path TEXT NOT NULL,
    property TEXT NOT NULL,
    policy_revision INTEGER NOT NULL,
    object_version TEXT NOT NULL CHECK (object_version ~ '^[0-9a-f]{64}$'),
    published_at TIMESTAMPTZ NOT NULL,
    compare_from DATE NOT NULL,
    basis_hash TEXT NOT NULL CHECK (basis_hash ~ '^[0-9a-f]{64}$'),
    windows JSONB NOT NULL CHECK (jsonb_typeof(windows)='object'),
    PRIMARY KEY (site_id,operation_id),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_operations(site_id,id),
    FOREIGN KEY (site_id,connection_id,object_type,object_id) REFERENCES seo.page_assets(site_id,connection_id,object_type,object_id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.page_operation_policies(site_id,revision)
);
CREATE INDEX seo_page_search_observations_scope ON seo.page_search_observations
    (site_id,connection_id,object_type,object_id,path,property,published_at DESC,operation_id DESC);
CREATE TRIGGER seo_page_search_observation_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.page_search_observations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.page_search_observation_resolutions (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('reassessed_decline','reassessed_no_decline','rolled_back','page_policy_changed',
        'object_identity_changed','search_property_changed')),
    evidence JSONB NOT NULL CHECK (jsonb_typeof(evidence)='object'),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,operation_id,status),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.page_search_observations(site_id,operation_id)
);
CREATE TRIGGER seo_page_search_observation_resolution_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.page_search_observation_resolutions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

-- Preserve pending observations for managed performance updates verified before this migration.
-- The versioned digest uses the same canonical fields as seoPageSearchComparison.basis.
WITH verified AS (
    SELECT d.site_id,o.id AS operation_id,d.connection_id,d.object_type,d.object_id,o.target_path,
        d.record->>'remote_identity' AS remote_identity,d.policy_revision,
        e.record#>>'{readback,remote_version}' AS object_version,
        COALESCE(NULLIF(e.record#>>'{readback,modified_gmt}','')::timestamp AT TIME ZONE 'UTC',e.observed_at) AS published_at,
        d.record#>'{evidence,search_archives,0}' AS report,
        d.record#>'{evidence,search_archives}' AS windows
    FROM seo.page_update_admissions d
    JOIN seo.page_assets p USING(site_id,connection_id,object_type,object_id)
    JOIN seo.release_operations o ON (o.site_id,o.task_id)=(d.site_id,d.task_id) AND o.action='update_published_post'
    JOIN seo.release_execution_events e ON (e.site_id,e.operation_id)=(o.site_id,o.id) AND e.event='verified'
    WHERE d.record->'reasons' ? 'search_clicks_declined'
      AND e.record#>>'{readback,remote_version}' ~ '^[0-9a-f]{64}$'
      AND d.record->>'remote_identity'<>''
)
INSERT INTO seo.page_search_observations
    (site_id,operation_id,connection_id,object_type,object_id,path,remote_identity,property,policy_revision,
     object_version,published_at,compare_from,basis_hash,windows)
SELECT v.site_id,v.operation_id,v.connection_id,v.object_type,v.object_id,v.target_path,v.remote_identity,
    v.report->>'property',v.policy_revision,v.object_version,v.published_at,
    (v.published_at AT TIME ZONE 'America/Los_Angeles')::date+1,
    encode(sha256(convert_to(concat_ws(E'\n','gsc-page-comparison@1',
        v.report->>'property',v.report->>'start_date',v.report->>'end_date',v.report->>'reported_url_days',
        v.report->>'clicks',v.report->>'impressions',p.report->>'start_date',p.report->>'end_date',
        p.report->>'reported_url_days',p.report->>'clicks',p.report->>'impressions'),'UTF8')),'hex'),
    jsonb_build_object('current',v.report,'previous',p.report)
FROM verified v CROSS JOIN LATERAL (
    SELECT w AS report FROM jsonb_array_elements(COALESCE(v.windows,'[]'::jsonb)) w
    WHERE w->>'property'=v.report->>'property'
      AND w->>'start_date'=((v.report->>'start_date')::date-7)::text
      AND w->>'end_date'=((v.report->>'start_date')::date-1)::text
      AND w->>'reported_url_days'='7'
    LIMIT 1
) p
WHERE v.report->>'reported_url_days'='7' AND v.report->>'property'<>'';

INSERT INTO seo.page_search_observation_resolutions(site_id,operation_id,status,evidence)
SELECT w.site_id,w.operation_id,'rolled_back',jsonb_build_object('restore_operation_id',op.id,
    'version',e.record#>>'{readback,remote_version}',
    'restored_at',COALESCE(NULLIF(e.record#>>'{readback,modified_gmt}','')::timestamp AT TIME ZONE 'UTC',e.observed_at))
FROM seo.page_search_observations w
JOIN seo.release_operations op ON (op.site_id,op.parent_id)=(w.site_id,w.operation_id) AND op.action='restore_release_update'
JOIN seo.release_execution_events e ON (e.site_id,e.operation_id)=(op.site_id,op.id) AND e.event='verified';

WITH interrupted AS (
    SELECT o.site_id,o.operation_id,
        CASE
            WHEN NOT c.is_current OR (p.path,p.asset_state)<>(o.path,'published') THEN 'object_identity_changed'
            WHEN policy.revision<>o.policy_revision THEN 'page_policy_changed'
            WHEN NOT COALESCE(gsc.enabled,false) OR gsc.property IS DISTINCT FROM o.property THEN 'search_property_changed'
        END AS status
    FROM seo.page_search_observations o
    JOIN seo.page_assets p USING(site_id,connection_id,object_type,object_id)
    JOIN seo.cms_connections c ON (c.site_id,c.id)=(o.site_id,o.connection_id)
    JOIN LATERAL (
        SELECT revision FROM seo.page_operation_policies r WHERE r.site_id=o.site_id ORDER BY revision DESC LIMIT 1
    ) policy ON true
    LEFT JOIN LATERAL (
        SELECT enabled,settings->>'property' AS property FROM seo.search_source_versions r
        WHERE (r.site_id,r.source)=(o.site_id,'gsc') ORDER BY revision DESC LIMIT 1
    ) gsc ON true
    WHERE NOT EXISTS (SELECT 1 FROM seo.page_search_observation_resolutions r
        WHERE (r.site_id,r.operation_id)=(o.site_id,o.operation_id))
)
INSERT INTO seo.page_search_observation_resolutions(site_id,operation_id,status,evidence)
SELECT site_id,operation_id,status,'{}'::jsonb FROM interrupted WHERE status IS NOT NULL;
