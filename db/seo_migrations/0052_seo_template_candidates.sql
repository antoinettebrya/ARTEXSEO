CREATE TABLE seo.template_implementation_runs (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    policy_revision INTEGER NOT NULL,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.template_discovery_policies(site_id,revision)
);
CREATE TRIGGER seo_template_implementation_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_implementation_runs
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_candidates (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision BETWEEN 1 AND 3),
    candidate_sha256 TEXT NOT NULL CHECK (candidate_sha256 ~ '^[0-9a-f]{64}$'),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,revision),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.template_implementation_runs(site_id,task_id)
);
CREATE TRIGGER seo_template_candidate_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_candidates
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_code_reviews (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    verdict TEXT NOT NULL CHECK (verdict IN ('passed','repair','blocked')),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,revision),
    FOREIGN KEY (site_id,task_id,revision) REFERENCES seo.template_candidates(site_id,task_id,revision)
);
CREATE TRIGGER seo_template_code_review_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_code_reviews
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

ALTER TABLE seo.task_stages
    DROP CONSTRAINT seo_workflow_stage_role,
    DROP CONSTRAINT seo_workflow_stage_contract,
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
            ('template_implementation','seo_content'),('template_code_review','seo_qa'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb,'7'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('template_implementation','template_code_review') THEN (
            definition->'contract_version'='8'::jsonb AND definition->>'proposal_revision' IN ('1','2','3')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen','search_sync','page_catalog') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->>'proposal_revision' IS NULL
        WHEN stage_type IN ('topic_research','topic_qa') THEN definition->'contract_version' IS NOT DISTINCT FROM '6'::jsonb
            AND definition->>'proposal_revision' IS NULL
        ELSE definition->>'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    );
