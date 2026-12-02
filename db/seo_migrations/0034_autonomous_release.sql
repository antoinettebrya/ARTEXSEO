ALTER TABLE seo.task_stages
    DROP CONSTRAINT seo_workflow_stage_role,
    DROP CONSTRAINT seo_workflow_stage_contract,
    DROP CONSTRAINT task_stages_check7,
    ADD CONSTRAINT seo_workflow_stage_role CHECK (
        (stage_type IN ('master','summary') AND role_key='seo_master')
        OR (stage_type='plan' AND role_key='seo_planner')
        OR (stage_type='specialist' AND role_key IN (
            'seo_researcher','seo_keyword_research','seo_technical','seo_content',
            'seo_on_page','seo_internal_link','seo_image','seo_wordpress'
        ))
        OR (stage_type,role_key) IN (('write','seo_content'),('review','seo_qa'),('repair','seo_repairer'),
            ('final_qa','seo_final_qa'),('release','seo_wordpress'),('monitor','seo_technical'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version'='3'::jsonb AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->'proposal_revision' IS NULL
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    ),
    ADD CONSTRAINT seo_workflow_stage_dispatch CHECK (
        (stage_type IN ('release','monitor') AND model_snapshot='null'::jsonb AND dispatch IS NULL
            AND reserved_tokens=0 AND actual_tokens IS NULL)
        OR (stage_type NOT IN ('release','monitor') AND (state<>'succeeded' OR dispatch IS NOT NULL))
    );

CREATE TABLE seo.release_policy_versions (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    id UUID NOT NULL,
    revision INTEGER NOT NULL CHECK (revision>0),
    actor_id UUID NOT NULL,
    membership_revision INTEGER NOT NULL CHECK (membership_revision>0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    settings JSONB NOT NULL CHECK (jsonb_typeof(settings)='object'),
    PRIMARY KEY (site_id,revision),
    UNIQUE (site_id,id,revision),
    FOREIGN KEY (site_id,actor_id) REFERENCES seo.site_memberships(site_id,account_id)
);
CREATE TRIGGER release_policy_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_policy_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

ALTER TABLE seo.autonomous_approvals ADD UNIQUE (site_id,task_id,id);

CREATE TABLE seo.release_operations (
    site_id TEXT NOT NULL,
    id UUID NOT NULL UNIQUE,
    task_id TEXT NOT NULL,
    target_path TEXT NOT NULL CHECK (length(target_path)<=161 AND target_path ~ '^/[a-z0-9]+([a-z0-9-]*[a-z0-9])?/?$'),
    approval_id UUID NOT NULL,
    policy_id UUID NOT NULL,
    policy_revision INTEGER NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('create_reviewed_draft','publish_owned_draft',
        'update_published_post','restore_release_update')),
    parent_id UUID,
    issued_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at>issued_at),
    fence_hash TEXT NOT NULL CHECK (fence_hash ~ '^[0-9a-f]{64}$'),
    payload BYTEA NOT NULL CHECK (octet_length(payload) BETWEEN 1 AND 262144),
    before_fields JSONB,
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,task_id,action),
    CHECK ((action IN ('publish_owned_draft','restore_release_update')) = (parent_id IS NOT NULL)),
    CHECK ((action='update_published_post') = (before_fields IS NOT NULL)),
    CHECK (before_fields IS NULL OR jsonb_typeof(before_fields)='object'),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.autonomous_content_runs(site_id,task_id),
    FOREIGN KEY (site_id,task_id,approval_id) REFERENCES seo.autonomous_approvals(site_id,task_id,id),
    FOREIGN KEY (site_id,policy_id,policy_revision) REFERENCES seo.release_policy_versions(site_id,id,revision),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision),
    FOREIGN KEY (site_id,parent_id) REFERENCES seo.release_operations(site_id,id)
);
CREATE INDEX release_operations_daily ON seo.release_operations(site_id,issued_at);
CREATE INDEX release_operations_target ON seo.release_operations(site_id,target_path,issued_at);
CREATE TRIGGER release_operations_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_operations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_execution_events (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    event TEXT NOT NULL CHECK (event IN ('dispatch','denied','delivery_unknown','readback_pending','conflict','verified')),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,operation_id,event),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_operations(site_id,id)
);
CREATE TRIGGER release_events_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_execution_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_revocations (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    actor_id UUID NOT NULL,
    revoked_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,operation_id),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_operations(site_id,id),
    FOREIGN KEY (site_id,actor_id) REFERENCES seo.site_memberships(site_id,account_id)
);
CREATE TRIGGER release_revocations_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_revocations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
