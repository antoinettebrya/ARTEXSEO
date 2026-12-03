CREATE TABLE seo.template_preview_results (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    stage_id UUID NOT NULL,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,revision),
    FOREIGN KEY (site_id,task_id,revision) REFERENCES seo.template_candidates(site_id,task_id,revision),
    FOREIGN KEY (site_id,task_id,stage_id) REFERENCES seo.task_stages(site_id,seo_task_id,id)
);
CREATE TRIGGER seo_template_preview_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_preview_results
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_preview_frames (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    route TEXT NOT NULL,
    width INTEGER NOT NULL CHECK (width IN (1440,412)),
    sha256 TEXT NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    image BYTEA NOT NULL CHECK (octet_length(image) BETWEEN 1 AND 1048576),
    PRIMARY KEY (site_id,task_id,revision,route,width),
    FOREIGN KEY (site_id,task_id,revision) REFERENCES seo.template_preview_results(site_id,task_id,revision)
);
CREATE TRIGGER seo_template_preview_frame_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_preview_frames
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_visual_attempts (
    site_id TEXT NOT NULL,
    id UUID NOT NULL,
    task_id TEXT NOT NULL,
    candidate_sha256 TEXT NOT NULL CHECK (candidate_sha256 ~ '^[0-9a-f]{64}$'),
    profile JSONB NOT NULL CHECK (jsonb_typeof(profile)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,task_id,candidate_sha256),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.template_implementation_runs(site_id,task_id)
);
CREATE TRIGGER seo_template_visual_attempt_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_visual_attempts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_visual_results (
    site_id TEXT NOT NULL,
    attempt_id UUID NOT NULL,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,attempt_id),
    FOREIGN KEY (site_id,attempt_id) REFERENCES seo.template_visual_attempts(site_id,id)
);
CREATE TRIGGER seo_template_visual_result_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_visual_results
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_file_releases (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    operation_id UUID NOT NULL UNIQUE,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id,revision) REFERENCES seo.template_candidates(site_id,task_id,revision)
);
CREATE TRIGGER seo_template_file_release_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_file_releases
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_file_release_events (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    event TEXT NOT NULL CHECK (event IN ('delivery_unknown','readback_pending','restore','restored','verified','conflict')),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,event),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.template_file_releases(site_id,task_id)
);
CREATE TRIGGER seo_template_file_release_event_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_file_release_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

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
            ('image_gen','seo_image_gen'),('search_sync','seo_researcher'),
            ('page_catalog','seo_technical'),('topic_research','seo_researcher'),('topic_qa','seo_qa'),
            ('template_implementation','seo_content'),('template_code_review','seo_qa'),('template_preview','seo_technical'),('template_visual_qa','seo_visual_qa'),('template_publish','seo_wordpress'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb,'7'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('template_implementation','template_code_review') THEN (
            definition->'contract_version'='8'::jsonb AND definition->>'proposal_revision' IN ('1','2','3')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen','search_sync','page_catalog','template_preview','template_visual_qa','template_publish') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->>'proposal_revision' IS NULL
        WHEN stage_type IN ('topic_research','topic_qa') THEN definition->'contract_version' IS NOT DISTINCT FROM '6'::jsonb
            AND definition->>'proposal_revision' IS NULL
        ELSE definition->>'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    ),
    ADD CONSTRAINT seo_workflow_stage_dispatch CHECK (
        (stage_type IN ('release','monitor','image_gen','search_sync','page_catalog','template_preview','template_visual_qa','template_publish')
            AND model_snapshot='null'::jsonb AND dispatch IS NULL AND reserved_tokens=0 AND actual_tokens IS NULL)
        OR (stage_type NOT IN ('release','monitor','image_gen','search_sync','page_catalog','template_preview','template_visual_qa','template_publish')
            AND (state<>'succeeded' OR dispatch IS NOT NULL))
    ),
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE WHEN stage_type IN ('release','monitor','image_gen','search_sync','template_publish') THEN 5 ELSE 3 END
    );
