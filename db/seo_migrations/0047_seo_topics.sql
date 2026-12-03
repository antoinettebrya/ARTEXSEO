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
            ('topic_research','seo_researcher'),('topic_qa','seo_qa'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen','search_sync') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->'proposal_revision' IS NULL
        WHEN stage_type IN ('topic_research','topic_qa') THEN definition->'contract_version' IS NOT DISTINCT FROM '6'::jsonb
            AND definition->'proposal_revision' IS NULL
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    );

ALTER TABLE seo.optimization_opportunities
    DROP CONSTRAINT optimization_opportunities_rule_check,
    ADD CONSTRAINT optimization_opportunities_rule_check CHECK (rule IN ('low_ctr','visibility','decline','topic'));

CREATE TABLE seo.topic_growth_versions (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    revision INTEGER NOT NULL CHECK (revision > 0),
    owner_id UUID NOT NULL REFERENCES seo.accounts(id),
    membership_revision INTEGER NOT NULL CHECK (membership_revision > 0),
    auto_discover BOOLEAN NOT NULL,
    auto_admit BOOLEAN NOT NULL CHECK (NOT auto_admit OR auto_discover),
    settings JSONB NOT NULL CHECK (jsonb_typeof(settings)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,revision)
);
CREATE TRIGGER topic_growth_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.topic_growth_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.topic_research_runs (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    policy_revision INTEGER NOT NULL,
    context JSONB NOT NULL CHECK (jsonb_typeof(context)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.topic_growth_versions(site_id,revision)
);
CREATE INDEX topic_research_due ON seo.topic_research_runs(site_id,policy_revision,created_at DESC);
CREATE TRIGGER topic_research_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.topic_research_runs
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.topic_versions (
    site_id TEXT NOT NULL,
    topic_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    task_id TEXT NOT NULL,
    policy_revision INTEGER NOT NULL,
    research_stage_id UUID NOT NULL,
    qa_stage_id UUID NOT NULL,
    recommendation TEXT NOT NULL CHECK (recommendation IN ('create_new','update_existing','defer','dismiss')),
    qa_outcome TEXT NOT NULL CHECK (qa_outcome IN ('approved','deferred','rejected')),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,topic_id,revision),
    UNIQUE (site_id,task_id,topic_id),
    FOREIGN KEY (site_id,topic_id) REFERENCES seo.optimization_opportunities(site_id,id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.topic_research_runs(site_id,task_id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.topic_growth_versions(site_id,revision),
    FOREIGN KEY (site_id,task_id,research_stage_id) REFERENCES seo.task_stages(site_id,seo_task_id,id),
    FOREIGN KEY (site_id,task_id,qa_stage_id) REFERENCES seo.task_stages(site_id,seo_task_id,id)
);
CREATE INDEX topic_versions_pending ON seo.topic_versions(site_id,policy_revision,created_at DESC)
    WHERE recommendation='create_new' AND qa_outcome='approved';
CREATE TRIGGER topic_version_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.topic_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.topic_version_evidence (
    site_id TEXT NOT NULL,
    topic_id TEXT NOT NULL,
    topic_revision INTEGER NOT NULL,
    archive_id UUID NOT NULL,
    PRIMARY KEY (site_id,topic_id,topic_revision,archive_id),
    FOREIGN KEY (site_id,topic_id,topic_revision) REFERENCES seo.topic_versions(site_id,topic_id,revision),
    FOREIGN KEY (site_id,archive_id) REFERENCES seo.search_archive_versions(site_id,id)
);
CREATE TRIGGER topic_version_evidence_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.topic_version_evidence
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.topic_keyword_aliases (
    site_id TEXT NOT NULL,
    language TEXT NOT NULL,
    market TEXT NOT NULL,
    keyword_key TEXT NOT NULL,
    topic_id TEXT NOT NULL,
    PRIMARY KEY (site_id,language,market,keyword_key),
    FOREIGN KEY (site_id,topic_id) REFERENCES seo.optimization_opportunities(site_id,id)
);
CREATE TRIGGER topic_alias_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.topic_keyword_aliases
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
