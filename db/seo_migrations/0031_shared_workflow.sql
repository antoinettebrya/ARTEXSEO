ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check, DROP CONSTRAINT seo_shared_task_fields;
ALTER TABLE seo.tasks
    ADD COLUMN workflow_models JSONB,
    ADD COLUMN workflow_revision INTEGER NOT NULL DEFAULT 0,
    ADD UNIQUE (site_id, id, shared_task_id),
    ADD CONSTRAINT tasks_kind_check CHECK (kind IN (
        'analysis','page_sync','gsc_sync','market_sync','page_proposal','material_analysis','body_proposal','page_enhancement','workflow'
    )),
    ADD CONSTRAINT seo_shared_task_fields CHECK (
        (shared_task_id IS NULL AND shared_intent_id IS NULL AND idempotency_key IS NULL
         AND request_hash IS NULL AND model_snapshot IS NULL AND dispatched_at IS NULL)
        OR
        (shared_task_id IS NOT NULL AND shared_intent_id IS NOT NULL AND site_profile_version IS NOT NULL
         AND idempotency_key IS NOT NULL AND request_hash IS NOT NULL AND model_snapshot IS NOT NULL
         AND run_owner IS NULL AND lease_until IS NULL AND kind IN ('analysis','workflow'))
    ),
    ADD CONSTRAINT seo_workflow_task_fields CHECK (
        (kind <> 'workflow' AND workflow_models IS NULL AND workflow_revision = 0)
        OR (kind = 'workflow' AND shared_task_id IS NOT NULL AND workflow_models IS NOT NULL
            AND jsonb_typeof(workflow_models) = 'object' AND workflow_revision BETWEEN 1 AND 3 AND dispatched_at IS NULL)
    );

CREATE FUNCTION seo.keep_workflow_admission() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.kind <> OLD.kind OR NEW.workflow_models IS DISTINCT FROM OLD.workflow_models
        OR NEW.workflow_revision NOT IN (OLD.workflow_revision, OLD.workflow_revision+1) THEN
        RAISE EXCEPTION 'SEO workflow admission is immutable';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER keep_workflow_admission BEFORE UPDATE ON seo.tasks
    FOR EACH ROW WHEN (OLD.kind = 'workflow' OR NEW.kind = 'workflow')
    EXECUTE FUNCTION seo.keep_workflow_admission();

CREATE TABLE seo.task_stages (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    seo_task_id TEXT NOT NULL,
    shared_task_id BIGINT NOT NULL,
    shared_intent_id BIGINT NOT NULL UNIQUE REFERENCES public.exploration_nodes(id) ON DELETE RESTRICT,
    stage_key TEXT NOT NULL CHECK (stage_key ~ '^[a-z][a-z0-9_-]{0,47}$'),
    graph_revision INTEGER NOT NULL CHECK (graph_revision BETWEEN 1 AND 3),
    revision INTEGER NOT NULL CHECK (revision BETWEEN 1 AND 3),
    current_attempt BOOLEAN NOT NULL DEFAULT true,
    role_key TEXT NOT NULL,
    stage_type TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'waiting' CHECK (state IN ('waiting','running','succeeded','failed','unknown','cancelled')),
    priority INTEGER NOT NULL CHECK (priority BETWEEN 0 AND 10),
    depends_on TEXT[] NOT NULL DEFAULT '{}' CHECK (cardinality(depends_on) <= 24),
    definition JSONB NOT NULL CHECK (jsonb_typeof(definition) = 'object'),
    input_snapshot JSONB,
    input_hash TEXT CHECK (input_hash ~ '^[0-9a-f]{64}$'),
    output_snapshot JSONB,
    output_hash TEXT CHECK (output_hash ~ '^[0-9a-f]{64}$'),
    model_snapshot JSONB NOT NULL,
    budget_snapshot JSONB NOT NULL,
    dispatch JSONB,
    reserved_tokens INTEGER NOT NULL DEFAULT 0 CHECK (reserved_tokens >= 0),
    actual_tokens BIGINT CHECK (actual_tokens >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    started_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    FOREIGN KEY (site_id, seo_task_id, shared_task_id) REFERENCES seo.tasks(site_id, id, shared_task_id),
    UNIQUE (shared_task_id, stage_key, revision),
    CHECK ((stage_type IN ('master','summary') AND role_key = 'seo_master')
        OR (stage_type = 'plan' AND role_key = 'seo_planner')
        OR (stage_type = 'specialist' AND role_key IN ('seo_researcher','seo_keyword_research','seo_technical'))),
    CHECK (NOT stage_key = ANY(depends_on)),
    CHECK ((input_snapshot IS NULL) = (input_hash IS NULL)),
    CHECK ((output_snapshot IS NULL) = (output_hash IS NULL)),
    CHECK ((dispatch IS NULL AND reserved_tokens = 0) OR
           (dispatch IS NOT NULL AND reserved_tokens > 0 AND input_snapshot IS NOT NULL)),
    CHECK ((state IN ('waiting','running')) = (completed_at IS NULL)),
    CHECK ((completed_at IS NULL) = (output_snapshot IS NULL)),
    CHECK (state <> 'succeeded' OR dispatch IS NOT NULL)
);
CREATE UNIQUE INDEX seo_task_stages_current ON seo.task_stages(shared_task_id, stage_key) WHERE current_attempt;
CREATE INDEX seo_task_stages_read ON seo.task_stages(site_id, seo_task_id, created_at, id);

CREATE FUNCTION seo.keep_workflow_stage_version() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP <> 'UPDATE' THEN
        RAISE EXCEPTION 'SEO workflow stage history is retained';
    END IF;
    IF (to_jsonb(OLD) - ARRAY['current_attempt','state','input_snapshot','input_hash','output_snapshot','output_hash',
        'dispatch','reserved_tokens','actual_tokens','started_at','completed_at']) IS DISTINCT FROM
       (to_jsonb(NEW) - ARRAY['current_attempt','state','input_snapshot','input_hash','output_snapshot','output_hash',
        'dispatch','reserved_tokens','actual_tokens','started_at','completed_at'])
        OR (NOT OLD.current_attempt AND NEW.current_attempt)
        OR (OLD.input_snapshot IS NOT NULL AND ROW(NEW.input_snapshot,NEW.input_hash) IS DISTINCT FROM ROW(OLD.input_snapshot,OLD.input_hash))
        OR (OLD.dispatch IS NOT NULL AND ROW(NEW.dispatch,NEW.reserved_tokens) IS DISTINCT FROM ROW(OLD.dispatch,OLD.reserved_tokens))
        OR (OLD.started_at IS NOT NULL AND NEW.started_at IS DISTINCT FROM OLD.started_at)
        OR (OLD.completed_at IS NOT NULL AND ROW(NEW.state,NEW.output_snapshot,NEW.output_hash,NEW.actual_tokens,NEW.completed_at)
            IS DISTINCT FROM ROW(OLD.state,OLD.output_snapshot,OLD.output_hash,OLD.actual_tokens,OLD.completed_at))
        OR (OLD.state = 'waiting' AND NEW.state NOT IN ('waiting','running','cancelled'))
        OR (OLD.state = 'running' AND NEW.state = 'waiting') THEN
        RAISE EXCEPTION 'invalid SEO workflow stage transition or version rewrite';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER keep_workflow_stage_version BEFORE UPDATE ON seo.task_stages
    FOR EACH ROW EXECUTE FUNCTION seo.keep_workflow_stage_version();
CREATE TRIGGER keep_workflow_stage_history BEFORE DELETE OR TRUNCATE ON seo.task_stages
    FOR EACH STATEMENT EXECUTE FUNCTION seo.keep_workflow_stage_version();

UPDATE public.agents SET enabled=true
WHERE agent_domain='seo' AND builtin AND NOT interactive_shell AND NOT web_search AND (
    (key='seo_master' AND role='main') OR
    (key IN ('seo_researcher','seo_keyword_research','seo_technical') AND role='worker')
);

WITH allowed(tool_key,role_key) AS (VALUES
    ('seo_read_site_profile','seo_master'),('seo_read_site_profile','seo_researcher'),
    ('seo_read_page_versions','seo_researcher'),('seo_read_page_versions','seo_keyword_research'),
    ('seo_read_page_versions','seo_technical'),('seo_read_mcp_summary','seo_researcher'),
    ('seo_read_mcp_summary','seo_technical')
), additions AS (
    SELECT tool.key,jsonb_agg(binding.role_key ORDER BY binding.role_key) AS roles
    FROM public.tools tool JOIN allowed binding ON binding.tool_key=tool.key
    WHERE tool.system AND tool.kind='builtin' AND NOT (tool.agents ? binding.role_key)
    GROUP BY tool.key
)
UPDATE public.tools tool SET agents=tool.agents || additions.roles FROM additions WHERE tool.key=additions.key;
