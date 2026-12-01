CREATE TABLE seo.approvals (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    proposal_type TEXT NOT NULL CHECK (proposal_type IN ('page_proposal', 'body_proposal', 'page_enhancement')),
    proposal_id TEXT NOT NULL,
    proposal_revision INTEGER NOT NULL CHECK (proposal_revision > 0),
    proposal_content_hash TEXT NOT NULL CHECK (proposal_content_hash ~ '^[0-9a-f]{64}$'),
    proposal_inputs_hash TEXT NOT NULL CHECK (proposal_inputs_hash ~ '^[0-9a-f]{64}$'),
    qa_task_id TEXT NOT NULL,
    qa_stage_id TEXT NOT NULL CHECK (qa_stage_id <> ''),
    action_count INTEGER NOT NULL CHECK (action_count BETWEEN 1 AND 6),
    dependency_count INTEGER NOT NULL CHECK (dependency_count BETWEEN 1 AND 64),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'revoked', 'expired', 'stale')),
    version INTEGER NOT NULL DEFAULT 1 CHECK (version > 0),
    execution_status TEXT NOT NULL DEFAULT 'not_started' CHECK (execution_status IN (
        'not_started', 'preflight_passed', 'claimed', 'simulated', 'blocked', 'reconciliation_required'
    )),
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at > created_at),
    record JSONB NOT NULL,
    metadata_id TEXT GENERATED ALWAYS AS (CASE WHEN proposal_type = 'page_proposal' THEN proposal_id END) STORED,
    body_id TEXT GENERATED ALWAYS AS (CASE WHEN proposal_type = 'body_proposal' THEN proposal_id END) STORED,
    body_context_hash TEXT GENERATED ALWAYS AS (CASE WHEN proposal_type = 'body_proposal' THEN record->'qa_binding'->>'qa_native_inputs_hash' END) STORED,
    enhancement_id TEXT GENERATED ALWAYS AS (CASE WHEN proposal_type = 'page_enhancement' THEN proposal_id END) STORED,
    UNIQUE (site_id, id),
    FOREIGN KEY (site_id, qa_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, metadata_id, proposal_revision, proposal_content_hash)
        REFERENCES seo.change_proposal_revisions(site_id, proposal_id, revision, content_hash),
    FOREIGN KEY (site_id, body_id, proposal_revision, proposal_content_hash, body_context_hash)
        REFERENCES seo.body_proposal_revisions(site_id, proposal_id, revision, content_hash, context_hash),
    FOREIGN KEY (site_id, enhancement_id, proposal_revision, proposal_content_hash, proposal_inputs_hash)
        REFERENCES seo.page_enhancement_revisions(site_id, proposal_id, revision, content_hash, inputs_hash),
    FOREIGN KEY (site_id, metadata_id, proposal_revision)
        REFERENCES seo.change_proposal_qa(site_id, proposal_id, revision),
    FOREIGN KEY (site_id, body_id, proposal_revision)
        REFERENCES seo.body_proposal_qa(site_id, proposal_id, revision),
    FOREIGN KEY (site_id, enhancement_id, proposal_revision)
        REFERENCES seo.page_enhancement_qa(site_id, proposal_id, revision),
    CHECK ((record->>'contract_version' = 'Approval@1' AND record->>'site_id' = site_id
        AND record->>'approval_id' = id::text AND record->'subject'->>'proposal_type' = proposal_type
        AND record->'subject'->>'proposal_id' = proposal_id AND record->'subject'->>'proposal_revision' = proposal_revision::text
        AND record->'subject'->>'proposal_content_hash' = proposal_content_hash
        AND record->'subject'->>'proposal_inputs_hash' = proposal_inputs_hash
        AND record->'qa_binding'->>'qa_task_id' = qa_task_id AND record->'qa_binding'->>'qa_stage_id' = qa_stage_id
        AND record->'qa_binding'->>'qa_status' = 'passed' AND record->'qa_binding'->>'qa_inputs_hash' = proposal_inputs_hash
        AND record->'qa_binding'->>'qa_native_inputs_hash' ~ '^[0-9a-f]{64}$'
        AND record->'qa_binding'->>'qa_content_hash' = proposal_content_hash
        AND record->'qa_binding'->>'qa_revision' = proposal_revision::text) IS TRUE)
);
CREATE INDEX seo_approvals_list ON seo.approvals(site_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX seo_approvals_one_open ON seo.approvals(site_id, proposal_type, proposal_id, proposal_revision)
    WHERE status IN ('pending', 'approved');

CREATE TABLE seo.approval_actions (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    ordinal INTEGER NOT NULL CHECK (ordinal > 0),
    action_type TEXT NOT NULL CHECK (action_type IN ('update_title', 'update_description', 'update_h1', 'update_image_alt',
        'update_body_blocks', 'create_body_draft', 'add_internal_links')),
    page_id TEXT,
    page_version_id TEXT,
    planned_path TEXT,
    destination_page_id TEXT,
    destination_version_id TEXT,
    record JSONB NOT NULL,
    UNIQUE (site_id, approval_id, ordinal),
    FOREIGN KEY (site_id, approval_id) REFERENCES seo.approvals(site_id, id),
    FOREIGN KEY (site_id, page_id, page_version_id) REFERENCES seo.page_versions(site_id, page_id, id),
    FOREIGN KEY (site_id, destination_page_id, destination_version_id) REFERENCES seo.page_versions(site_id, page_id, id),
    CHECK ((page_id IS NULL) = (page_version_id IS NULL) AND (page_id IS NULL) <> (planned_path IS NULL)),
    CHECK ((destination_page_id IS NULL) = (destination_version_id IS NULL) AND
        (action_type = 'add_internal_links') = (destination_page_id IS NOT NULL)),
    CHECK ((record->>'action_id' = id::text AND record->>'action_type' = action_type
        AND record->>'target_page_id' IS NOT DISTINCT FROM page_id
        AND record->>'target_page_version_id' IS NOT DISTINCT FROM page_version_id
        AND record->>'planned_path' IS NOT DISTINCT FROM planned_path
        AND record->>'link_destination_page_id' IS NOT DISTINCT FROM destination_page_id
        AND record->>'link_destination_page_version_id' IS NOT DISTINCT FROM destination_version_id
        AND length(record->>'locator') > 0 AND record->>'expected_before_hash' ~ '^[0-9a-f]{64}$'
        AND record->>'approved_after_hash' ~ '^[0-9a-f]{64}$'
        AND record->>'operation_payload_hash' ~ '^[0-9a-f]{64}$') IS TRUE)
);

CREATE TABLE seo.approval_dependencies (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    ordinal INTEGER NOT NULL CHECK (ordinal > 0),
    kind TEXT NOT NULL CHECK (kind IN ('source_page', 'target_page', 'material_page', 'body_revision', 'metadata_revision',
        'material_collection', 'material_analysis', 'material_qa', 'material_version', 'parent_report', 'parent_brief', 'qa', 'link_snapshot')),
    object_id TEXT NOT NULL CHECK (object_id <> ''),
    version_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision >= 0),
    content_hash TEXT NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    page_id TEXT GENERATED ALWAYS AS (CASE WHEN kind IN ('source_page', 'target_page', 'material_page') THEN object_id END) STORED,
    body_id TEXT GENERATED ALWAYS AS (CASE WHEN kind = 'body_revision' THEN object_id END) STORED,
    metadata_id TEXT GENERATED ALWAYS AS (CASE WHEN kind = 'metadata_revision' THEN object_id END) STORED,
    report_id TEXT GENERATED ALWAYS AS (CASE WHEN kind = 'parent_report' THEN object_id END) STORED,
    material_set_id TEXT GENERATED ALWAYS AS (CASE WHEN kind IN ('material_collection', 'material_analysis', 'material_qa') THEN object_id END) STORED,
    material_version_id TEXT GENERATED ALWAYS AS (CASE WHEN kind = 'material_version' THEN object_id END) STORED,
    qa_task_id TEXT GENERATED ALWAYS AS (CASE WHEN kind = 'qa' THEN object_id END) STORED,
    snapshot_id TEXT GENERATED ALWAYS AS (CASE WHEN kind = 'link_snapshot' THEN object_id END) STORED,
    PRIMARY KEY (site_id, approval_id, ordinal),
    UNIQUE (site_id, approval_id, kind, object_id, version_id, revision),
    FOREIGN KEY (site_id, approval_id) REFERENCES seo.approvals(site_id, id),
    FOREIGN KEY (site_id, page_id, version_id) REFERENCES seo.page_versions(site_id, page_id, id),
    FOREIGN KEY (site_id, body_id, revision, content_hash, version_id)
        REFERENCES seo.body_proposal_revisions(site_id, proposal_id, revision, content_hash, context_hash),
    FOREIGN KEY (site_id, metadata_id, revision, content_hash) REFERENCES seo.change_proposal_revisions(site_id, proposal_id, revision, content_hash),
    FOREIGN KEY (site_id, report_id, revision) REFERENCES seo.report_versions(site_id, report_id, version),
    FOREIGN KEY (site_id, material_set_id) REFERENCES seo.material_sets(site_id, id),
    FOREIGN KEY (site_id, material_version_id) REFERENCES seo.material_versions(site_id, id),
    FOREIGN KEY (site_id, qa_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, snapshot_id) REFERENCES seo.link_snapshots(site_id, id)
);

CREATE TABLE seo.approval_requests (
    site_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL CHECK (idempotency_key ~ '^[a-zA-Z0-9_-]{8,128}$'),
    request_hash TEXT NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    approval_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id, idempotency_key),
    FOREIGN KEY (site_id, approval_id) REFERENCES seo.approvals(site_id, id)
);

CREATE TABLE seo.approval_events (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    version INTEGER NOT NULL CHECK (version > 0),
    event_type TEXT NOT NULL CHECK (event_type IN ('requested', 'approved', 'rejected', 'revoked', 'expired', 'stale')),
    status TEXT NOT NULL CHECK (status = CASE WHEN event_type = 'requested' THEN 'pending' ELSE event_type END),
    actor_kind TEXT NOT NULL,
    actor_id TEXT NOT NULL CHECK (actor_id <> ''),
    reason_code TEXT NOT NULL CHECK (reason_code <> ''),
    created_at TIMESTAMPTZ NOT NULL,
    UNIQUE (site_id, approval_id, version),
    UNIQUE (site_id, approval_id, version, status, actor_kind, actor_id),
    FOREIGN KEY (site_id, approval_id) REFERENCES seo.approvals(site_id, id),
    CHECK ((event_type = 'requested' AND version = 1 AND actor_kind IN ('workspace_credential', 'account')) OR
        (event_type IN ('approved', 'rejected', 'revoked') AND version > 1 AND actor_kind = 'account') OR
        (event_type IN ('expired', 'stale') AND version > 1 AND actor_kind = 'system'))
);

CREATE TABLE seo.approval_decisions (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    version INTEGER NOT NULL CHECK (version > 1),
    decision TEXT NOT NULL CHECK (decision IN ('approved', 'rejected', 'revoked')),
    actor_kind TEXT NOT NULL CHECK (actor_kind = 'account'),
    actor_id TEXT NOT NULL CHECK (actor_id <> ''),
    created_at TIMESTAMPTZ NOT NULL,
    UNIQUE (site_id, approval_id, version),
    FOREIGN KEY (site_id, approval_id, version, decision, actor_kind, actor_id)
        REFERENCES seo.approval_events(site_id, approval_id, version, status, actor_kind, actor_id)
);

CREATE FUNCTION seo.protect_approval_history() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'SEO approval history is append-only' USING ERRCODE = '55000';
END;
$$;

CREATE TRIGGER approval_no_delete BEFORE DELETE OR TRUNCATE ON seo.approvals
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_actions_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_actions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_dependencies_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_dependencies
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_requests_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_requests
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_events_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_decisions_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_decisions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE FUNCTION seo.validate_approval_state() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.status <> 'pending' OR NEW.version <> 1 OR NEW.execution_status <> 'not_started' THEN
            RAISE EXCEPTION 'SEO approval must begin as pending' USING ERRCODE = '55000';
        END IF;
    ELSIF (to_jsonb(NEW) - ARRAY['status', 'version', 'metadata_id', 'body_id', 'body_context_hash', 'enhancement_id']) <>
          (to_jsonb(OLD) - ARRAY['status', 'version', 'metadata_id', 'body_id', 'body_context_hash', 'enhancement_id'])
          OR NEW.version <> OLD.version + 1
          OR NOT ((OLD.status = 'pending' AND NEW.status IN ('approved', 'rejected', 'expired', 'stale'))
                  OR (OLD.status = 'approved' AND NEW.status IN ('revoked', 'expired', 'stale'))) THEN
        RAISE EXCEPTION 'invalid SEO approval transition or contract rewrite' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER approval_state_guard BEFORE INSERT OR UPDATE ON seo.approvals
    FOR EACH ROW EXECUTE FUNCTION seo.validate_approval_state();

CREATE FUNCTION seo.validate_approval_scope_ordinal() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    slots INTEGER;
BEGIN
    SELECT CASE WHEN TG_TABLE_NAME = 'approval_actions' THEN action_count ELSE dependency_count END
    INTO slots FROM seo.approvals WHERE site_id = NEW.site_id AND id = NEW.approval_id;
    IF slots IS NULL OR NEW.ordinal > slots THEN
        RAISE EXCEPTION 'SEO approval scope is sealed' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER approval_actions_scope BEFORE INSERT ON seo.approval_actions
    FOR EACH ROW EXECUTE FUNCTION seo.validate_approval_scope_ordinal();
CREATE TRIGGER approval_dependencies_scope BEFORE INSERT ON seo.approval_dependencies
    FOR EACH ROW EXECUTE FUNCTION seo.validate_approval_scope_ordinal();

CREATE FUNCTION seo.validate_approval_event() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    parent seo.approvals%ROWTYPE;
BEGIN
    SELECT * INTO parent FROM seo.approvals WHERE site_id = NEW.site_id AND id = NEW.approval_id;
    IF NOT FOUND OR parent.status <> NEW.status OR parent.version <> NEW.version
       OR (NEW.event_type = 'requested' AND
           ((parent.record->'requester'->>'kind', parent.record->'requester'->>'id') IS DISTINCT FROM (NEW.actor_kind, NEW.actor_id)))
       OR (NEW.actor_kind = 'account' AND NEW.event_type <> 'requested'
           AND parent.record->'policy_snapshot'->>'requester_approver_separation' = 'true'
           AND ((parent.record->'requester'->>'kind', parent.record->'requester'->>'id') IS NOT DISTINCT FROM (NEW.actor_kind, NEW.actor_id))) THEN
        RAISE EXCEPTION 'SEO approval audit event does not match the current transition' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER approval_event_guard BEFORE INSERT ON seo.approval_events
    FOR EACH ROW EXECUTE FUNCTION seo.validate_approval_event();

CREATE FUNCTION seo.check_approval_commit() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM seo.approval_events WHERE site_id = NEW.site_id AND approval_id = NEW.id
        AND version = NEW.version AND status = NEW.status
    ) OR (NEW.status IN ('approved', 'rejected', 'revoked') AND NOT EXISTS (
        SELECT 1 FROM seo.approval_decisions WHERE site_id = NEW.site_id AND approval_id = NEW.id AND version = NEW.version
    )) OR (TG_OP = 'INSERT' AND (
        (SELECT count(*) FROM seo.approval_actions WHERE site_id = NEW.site_id AND approval_id = NEW.id) <> NEW.action_count
        OR (SELECT count(*) FROM seo.approval_dependencies WHERE site_id = NEW.site_id AND approval_id = NEW.id) <> NEW.dependency_count
    )) THEN
        RAISE EXCEPTION 'SEO approval requires its full scope and audit record' USING ERRCODE = '55000';
    END IF;
    RETURN NULL;
END;
$$;

CREATE CONSTRAINT TRIGGER approval_complete_audit AFTER INSERT OR UPDATE ON seo.approvals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION seo.check_approval_commit();
