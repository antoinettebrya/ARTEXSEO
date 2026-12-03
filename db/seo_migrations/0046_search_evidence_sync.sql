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
            ('image_gen','seo_image_gen'),('search_sync','seo_researcher'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen','search_sync') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->'proposal_revision' IS NULL
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    ),
    ADD CONSTRAINT seo_workflow_stage_dispatch CHECK (
        (stage_type IN ('release','monitor','image_gen','search_sync') AND model_snapshot='null'::jsonb AND dispatch IS NULL
            AND reserved_tokens=0 AND actual_tokens IS NULL)
        OR (stage_type NOT IN ('release','monitor','image_gen','search_sync') AND (state<>'succeeded' OR dispatch IS NOT NULL))
    ),
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE WHEN stage_type IN ('release','monitor','image_gen','search_sync') THEN 5 ELSE 3 END
    );

CREATE TABLE seo.search_source_versions (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    source TEXT NOT NULL CHECK (source IN ('gsc','market','pages')),
    revision INTEGER NOT NULL CHECK (revision > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    owner_id UUID NOT NULL REFERENCES seo.accounts(id),
    membership_revision INTEGER NOT NULL CHECK (membership_revision > 0),
    enabled BOOLEAN NOT NULL,
    interval_hours INTEGER NOT NULL CHECK (interval_hours BETWEEN 1 AND 720),
    settings JSONB NOT NULL CHECK (jsonb_typeof(settings)='object'),
    auth_scope TEXT NOT NULL DEFAULT '',
    credential TEXT,
    PRIMARY KEY (site_id,source,revision),
    CHECK (NOT enabled OR source='pages' OR credential IS NOT NULL)
);
CREATE TRIGGER search_source_version_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.search_source_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.search_sync_plans (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    standalone BOOLEAN NOT NULL,
    plan JSONB NOT NULL CHECK (jsonb_typeof(plan)='array'),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id)
);
CREATE TRIGGER search_sync_plan_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.search_sync_plans
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.search_sync_attempts (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    source TEXT NOT NULL,
    revision INTEGER NOT NULL,
    kind TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    claim_hash TEXT NOT NULL,
    requested JSONB NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('dispatching','ready','empty','waiting','failed','unknown','revoked')),
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    finished_at TIMESTAMPTZ,
    next_at TIMESTAMPTZ,
    reason TEXT NOT NULL DEFAULT '',
    provider_request_id TEXT NOT NULL DEFAULT '',
    cost_micro_usd BIGINT CHECK (cost_micro_usd>=0),
    diagnostic JSONB,
    UNIQUE (site_id,id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,source,revision) REFERENCES seo.search_source_versions(site_id,source,revision)
);
CREATE INDEX search_sync_attempt_task ON seo.search_sync_attempts(site_id,task_id,fingerprint,started_at DESC);
CREATE INDEX search_sync_attempt_source ON seo.search_sync_attempts(site_id,source,revision,started_at DESC);
CREATE INDEX search_sync_attempt_unknown ON seo.search_sync_attempts(site_id,fingerprint)
    WHERE source='market' AND state IN ('dispatching','unknown');

CREATE TABLE seo.search_archive_versions (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    source TEXT NOT NULL,
    revision INTEGER NOT NULL,
    kind TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('ready','empty')),
    requested JSONB NOT NULL,
    captured_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    version JSONB NOT NULL CHECK (jsonb_typeof(version)='object'),
    UNIQUE (site_id,id),
    FOREIGN KEY (site_id,id) REFERENCES seo.search_sync_attempts(site_id,id),
    FOREIGN KEY (site_id,source,revision) REFERENCES seo.search_source_versions(site_id,source,revision)
);
CREATE INDEX search_archive_fresh ON seo.search_archive_versions(site_id,source,revision,fingerprint,captured_at DESC);
CREATE TRIGGER search_archive_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.search_archive_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.search_evidence_sets (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    frozen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    selection JSONB NOT NULL CHECK (jsonb_typeof(selection)='array'),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.search_sync_plans(site_id,task_id)
);
CREATE TRIGGER search_evidence_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.search_evidence_sets
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
