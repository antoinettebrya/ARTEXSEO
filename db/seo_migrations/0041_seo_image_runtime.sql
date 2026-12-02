ALTER TABLE seo.task_stages
    DROP CONSTRAINT seo_workflow_stage_role,
    DROP CONSTRAINT seo_workflow_stage_contract,
    DROP CONSTRAINT seo_workflow_stage_dispatch,
    DROP CONSTRAINT task_stages_revision_check,
    ADD CONSTRAINT seo_workflow_stage_role CHECK (
        (stage_type IN ('master','summary') AND role_key='seo_master')
        OR (stage_type='plan' AND role_key='seo_planner')
        OR (stage_type='specialist' AND role_key IN (
            'seo_researcher','seo_keyword_research','seo_technical','seo_content',
            'seo_on_page','seo_internal_link','seo_image','seo_wordpress'
        ))
        OR (stage_type,role_key) IN (('write','seo_content'),('review','seo_qa'),('repair','seo_repairer'),
            ('final_qa','seo_final_qa'),('release','seo_wordpress'),('monitor','seo_technical'),
            ('image_gen','seo_image_gen'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->'proposal_revision' IS NULL
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    ),
    ADD CONSTRAINT seo_workflow_stage_dispatch CHECK (
        (stage_type IN ('release','monitor','image_gen') AND model_snapshot='null'::jsonb AND dispatch IS NULL
            AND reserved_tokens=0 AND actual_tokens IS NULL)
        OR (stage_type NOT IN ('release','monitor','image_gen') AND (state<>'succeeded' OR dispatch IS NOT NULL))
    ),
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE WHEN stage_type IN ('release','monitor','image_gen') THEN 5 ELSE 3 END
    );

CREATE TABLE seo.image_attempts (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    stage_id UUID NOT NULL,
    proposal_revision INTEGER NOT NULL CHECK (proposal_revision BETWEEN 1 AND 4),
    content_hash TEXT NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    plan_id TEXT NOT NULL CHECK (plan_id ~ '^[a-z][a-z0-9_-]{0,31}$'),
    generation INTEGER NOT NULL CHECK (generation BETWEEN 1 AND 3),
    kind TEXT NOT NULL CHECK (kind IN ('generate','visual')),
    attempt INTEGER NOT NULL CHECK (attempt BETWEEN 1 AND 3),
    asset_id UUID,
    claim_hash TEXT NOT NULL CHECK (claim_hash ~ '^[0-9a-f]{64}$'),
    model JSONB NOT NULL CHECK (jsonb_typeof(model) = 'object'),
    reserved_micros BIGINT NOT NULL CHECK (reserved_micros > 0),
    reserved_tokens INTEGER NOT NULL CHECK (reserved_tokens >= 0),
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (site_id,task_id,stage_id) REFERENCES seo.task_stages(site_id,seo_task_id,id),
    FOREIGN KEY (site_id,asset_id) REFERENCES seo.image_assets(site_id,id),
    UNIQUE (site_id,task_id,proposal_revision,plan_id,generation,kind,attempt),
    CHECK ((kind = 'generate' AND attempt = 1 AND asset_id IS NULL AND reserved_tokens = 0)
        OR (kind = 'visual' AND asset_id IS NOT NULL AND reserved_tokens > 0))
);
CREATE INDEX seo_image_attempts_spend ON seo.image_attempts(site_id,started_at);
CREATE TRIGGER image_attempt_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.image_attempts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.image_attempt_results (
    attempt_id UUID PRIMARY KEY REFERENCES seo.image_attempts(id),
    status TEXT NOT NULL CHECK (status IN ('generated','passed','rejected','retry','denied','unknown')),
    detail JSONB NOT NULL CHECK (jsonb_typeof(detail) = 'object'),
    detail_hash TEXT NOT NULL CHECK (detail_hash ~ '^[0-9a-f]{64}$'),
    charged_micros BIGINT NOT NULL CHECK (charged_micros >= 0),
    input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
    output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
    completed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE TRIGGER image_attempt_result_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.image_attempt_results
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
