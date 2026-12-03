ALTER TABLE seo.task_stages
    DROP CONSTRAINT seo_workflow_stage_role,
    DROP CONSTRAINT seo_workflow_stage_contract,
    DROP CONSTRAINT seo_workflow_stage_dispatch,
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
            ('page_catalog','seo_technical'),('topic_research','seo_researcher'),('topic_qa','seo_qa'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb,'7'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen','search_sync','page_catalog') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->'proposal_revision' IS NULL
        WHEN stage_type IN ('topic_research','topic_qa') THEN definition->'contract_version' IS NOT DISTINCT FROM '6'::jsonb
            AND definition->'proposal_revision' IS NULL
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    ),
    ADD CONSTRAINT seo_workflow_stage_dispatch CHECK (
        (stage_type IN ('release','monitor','image_gen','search_sync','page_catalog') AND model_snapshot='null'::jsonb AND dispatch IS NULL
            AND reserved_tokens=0 AND actual_tokens IS NULL)
        OR (stage_type NOT IN ('release','monitor','image_gen','search_sync','page_catalog') AND (state<>'succeeded' OR dispatch IS NOT NULL))
    );

CREATE TABLE seo.page_operation_policies (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    revision INTEGER NOT NULL CHECK (revision > 0),
    actor_id UUID NOT NULL REFERENCES seo.accounts(id),
    membership_revision INTEGER NOT NULL CHECK (membership_revision > 0),
    settings JSONB NOT NULL CHECK (jsonb_typeof(settings) = 'object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,revision)
);
CREATE TRIGGER seo_page_operation_policy_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.page_operation_policies
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.page_catalog_cycles (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    cycle BIGINT NOT NULL DEFAULT 1 CHECK (cycle > 0),
    cursor JSONB,
    scanned BIGINT NOT NULL DEFAULT 0,
    last_completed_at TIMESTAMPTZ,
    last_full_at TIMESTAMPTZ,
    watermark TEXT NOT NULL DEFAULT '',
    next_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    failure TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (site_id,connection_id),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);

CREATE TABLE seo.page_assets (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    object_type TEXT NOT NULL CHECK (object_type IN ('post','page')),
    object_id BIGINT NOT NULL CHECK (object_id > 0),
    path TEXT NOT NULL,
    url TEXT NOT NULL,
    title TEXT NOT NULL,
    author_id BIGINT NOT NULL CHECK (author_id >= 0),
    remote_modified_at TIMESTAMPTZ NOT NULL,
    remote_version TEXT NOT NULL,
    content_format TEXT NOT NULL,
    capability TEXT NOT NULL,
    asset_state TEXT NOT NULL DEFAULT 'published' CHECK (asset_state IN ('published','missing','redirected')),
    managed_source TEXT NOT NULL DEFAULT '' CHECK (managed_source IN ('','existing','system')),
    catalog_cycle BIGINT NOT NULL,
    last_checked_at TIMESTAMPTZ,
    next_due_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    evidence_version TEXT,
    last_page_version TEXT NOT NULL DEFAULT '',
    result TEXT NOT NULL DEFAULT 'pending',
    failure TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (site_id,connection_id,object_type,object_id),
    FOREIGN KEY (site_id,connection_id) REFERENCES seo.page_catalog_cycles(site_id,connection_id)
);
CREATE INDEX seo_page_assets_path ON seo.page_assets(site_id,connection_id,path);
CREATE INDEX seo_page_assets_due ON seo.page_assets(site_id,connection_id,next_due_at,object_id)
    WHERE asset_state='published';


ALTER TABLE seo.optimization_opportunities
    DROP CONSTRAINT optimization_opportunities_rule_check,
    ADD CONSTRAINT optimization_opportunities_rule_check CHECK (rule IN ('low_ctr','visibility','decline','topic','page'));

CREATE TABLE seo.page_optimization_opportunities (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    object_type TEXT NOT NULL,
    object_id BIGINT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    opportunity_id TEXT,
    remote_version TEXT NOT NULL,
    evidence_version TEXT NOT NULL,
    reasons TEXT[] NOT NULL CHECK (cardinality(reasons) > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,connection_id,object_type,object_id,revision),
    FOREIGN KEY (site_id,opportunity_id) REFERENCES seo.optimization_opportunities(site_id,id),
    FOREIGN KEY (site_id,connection_id,object_type,object_id) REFERENCES seo.page_assets(site_id,connection_id,object_type,object_id)
);
CREATE TRIGGER seo_page_optimization_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.page_optimization_opportunities
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.page_catalog_runs (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    policy_revision INTEGER NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('inventory','check')),
    plan JSONB NOT NULL CHECK (jsonb_typeof(plan)='object'),
    result JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.page_operation_policies(site_id,revision),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);
CREATE INDEX seo_page_catalog_runs_site ON seo.page_catalog_runs(site_id,kind,created_at DESC);

CREATE TABLE seo.page_check_observations (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    object_type TEXT NOT NULL,
    object_id BIGINT NOT NULL,
    task_id TEXT NOT NULL,
    remote_version TEXT NOT NULL,
    evidence_version TEXT,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    result TEXT NOT NULL,
    reason TEXT NOT NULL,
    evidence JSONB NOT NULL CHECK (jsonb_typeof(evidence)='object'),
    PRIMARY KEY (site_id,task_id,object_type,object_id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.page_catalog_runs(site_id,task_id),
    FOREIGN KEY (site_id,connection_id,object_type,object_id) REFERENCES seo.page_assets(site_id,connection_id,object_type,object_id)
);
CREATE TRIGGER seo_page_check_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.page_check_observations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
