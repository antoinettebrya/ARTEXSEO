ALTER TABLE seo.task_stages
    DROP CONSTRAINT seo_workflow_stage_role,
    DROP CONSTRAINT seo_workflow_specialist_contract,
    ADD UNIQUE (site_id, seo_task_id, id),
    ADD CONSTRAINT seo_workflow_stage_role CHECK (
        (stage_type IN ('master','summary') AND role_key='seo_master')
        OR (stage_type='plan' AND role_key='seo_planner')
        OR (stage_type='specialist' AND role_key IN (
            'seo_researcher','seo_keyword_research','seo_technical','seo_content',
            'seo_on_page','seo_internal_link','seo_image','seo_wordpress'
        ))
        OR (stage_type, role_key) IN (('write','seo_content'),('review','seo_qa'),
            ('repair','seo_repairer'),('final_qa','seo_final_qa'))
    ),
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version'='3'::jsonb AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    );

CREATE TABLE seo.autonomous_policy_versions (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    id UUID NOT NULL,
    revision INTEGER NOT NULL CHECK (revision>0),
    enabled BOOLEAN NOT NULL,
    actor_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    settings JSONB NOT NULL CHECK (jsonb_typeof(settings)='object'),
    PRIMARY KEY (site_id, revision),
    UNIQUE (site_id, id, revision),
    FOREIGN KEY (site_id, actor_id) REFERENCES seo.site_memberships(site_id, account_id)
);
CREATE TRIGGER autonomous_policy_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.autonomous_policy_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.autonomous_content_runs (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    proposal_id UUID NOT NULL UNIQUE,
    policy_id UUID NOT NULL,
    policy_revision INTEGER NOT NULL,
    target_path TEXT NOT NULL CHECK (target_path LIKE '/%'),
    page_id TEXT,
    page_version_id TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id, task_id),
    UNIQUE (site_id, task_id, proposal_id, policy_id, policy_revision),
    CHECK ((page_id IS NULL) = (page_version_id IS NULL)),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, policy_id, policy_revision) REFERENCES seo.autonomous_policy_versions(site_id, id, revision),
    FOREIGN KEY (site_id,page_id,page_version_id) REFERENCES seo.page_versions(site_id,page_id,id)
);
CREATE INDEX autonomous_proposals_daily ON seo.autonomous_content_runs(site_id, created_at);
CREATE TRIGGER autonomous_content_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.autonomous_content_runs
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.autonomous_approvals (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    id UUID NOT NULL UNIQUE,
    version INTEGER NOT NULL DEFAULT 1 CHECK (version=1),
    actor_type TEXT NOT NULL DEFAULT 'system_policy' CHECK (actor_type='system_policy'),
    proposal_id UUID NOT NULL,
    proposal_revision INTEGER NOT NULL CHECK (proposal_revision BETWEEN 1 AND 4),
    policy_id UUID NOT NULL,
    policy_revision INTEGER NOT NULL,
    content_stage_id UUID NOT NULL,
    reviewer_stage_id UUID NOT NULL,
    final_stage_id UUID NOT NULL,
    content_hash TEXT NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    source_hash TEXT NOT NULL CHECK (source_hash ~ '^[0-9a-f]{64}$'),
    qa_hash TEXT NOT NULL CHECK (qa_hash ~ '^[0-9a-f]{64}$'),
    allowed_actions TEXT[] NOT NULL CHECK (cardinality(allowed_actions)=1
        AND allowed_actions <@ ARRAY['create_body_draft','update_body_blocks']::TEXT[]),
    issued_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at>issued_at),
    PRIMARY KEY (site_id, id),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, task_id, proposal_id, policy_id, policy_revision)
        REFERENCES seo.autonomous_content_runs(site_id, task_id, proposal_id, policy_id, policy_revision),
    FOREIGN KEY (site_id, task_id, content_stage_id) REFERENCES seo.task_stages(site_id, seo_task_id, id),
    FOREIGN KEY (site_id, task_id, reviewer_stage_id) REFERENCES seo.task_stages(site_id, seo_task_id, id),
    FOREIGN KEY (site_id, task_id, final_stage_id) REFERENCES seo.task_stages(site_id, seo_task_id, id)
);
CREATE INDEX autonomous_approvals_daily ON seo.autonomous_approvals(site_id, issued_at);
CREATE TRIGGER autonomous_approval_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.autonomous_approvals
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.autonomous_approval_revocations (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    actor_id UUID NOT NULL,
    revoked_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    reason TEXT NOT NULL CHECK (length(reason) BETWEEN 1 AND 240),
    PRIMARY KEY (site_id, approval_id),
    FOREIGN KEY (site_id, approval_id) REFERENCES seo.autonomous_approvals(site_id,id),
    FOREIGN KEY (site_id, actor_id) REFERENCES seo.site_memberships(site_id, account_id)
);
CREATE TRIGGER autonomous_revocation_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.autonomous_approval_revocations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

UPDATE public.agents SET enabled=true
WHERE key='seo_qa' AND agent_domain='seo' AND role='worker' AND builtin
  AND NOT interactive_shell AND NOT web_search;
