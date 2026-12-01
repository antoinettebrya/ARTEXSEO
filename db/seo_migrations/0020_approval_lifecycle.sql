-- 0018 can be applied in the same transaction and leave audit checks queued.
SET CONSTRAINTS seo.approval_complete_audit IMMEDIATE;
SET CONSTRAINTS seo.approval_complete_audit DEFERRED;

ALTER TABLE seo.approvals DROP CONSTRAINT approvals_status_check,
    ADD CONSTRAINT approvals_status_check CHECK (status IN ('pending','approved','rejected','revoked','expired','stale','withdrawn'));

-- Preserve the status/event equivalence check. Replace the event and actor enums.
DO $$
DECLARE constraint_name TEXT;
BEGIN
    FOR constraint_name IN SELECT conname FROM pg_constraint
        WHERE conrelid='seo.approval_events'::regclass AND contype='c'
        AND (SELECT attnum FROM pg_attribute WHERE attrelid=conrelid AND attname='event_type')=ANY(conkey)
        AND NOT ((SELECT attnum FROM pg_attribute WHERE attrelid=conrelid AND attname='status')=ANY(conkey))
    LOOP
        EXECUTE format('ALTER TABLE seo.approval_events DROP CONSTRAINT %I', constraint_name);
    END LOOP;
END;
$$;

ALTER TABLE seo.approval_events ADD CONSTRAINT approval_lifecycle_event_types CHECK (
    (event_type='requested' AND version=1 AND actor_kind IN ('workspace_credential','account')) OR
    (event_type IN ('approved','rejected','withdrawn','revoked') AND version>1 AND actor_kind='account') OR
    (event_type IN ('expired','stale') AND version>1 AND actor_kind='system'));

CREATE FUNCTION seo.approval_lifecycle_policy_v1() RETURNS JSONB LANGUAGE sql IMMUTABLE AS $$
    SELECT '{"contract_version":"LifecyclePolicy@1","policy_version":"seo-lifecycle-1",
        "revoke_permissions":["site_owner_except_requester","original_approver_with_review_permission"],
        "withdrawal_permissions":["original_requester_with_request_permission"],
        "expiry_policy":"postgres_clock_expires_at_inclusive",
        "dependency_invalidation_policy":"pinned_basis_and_independent_qa",
        "membership_change_policy":"active_accounts_and_original_membership_revisions",
        "reapproval_policy":"terminal_parent_current_revision_new_independent_qa",
        "audit_requirements":["same_transaction","version_cas","immutable_event_and_human_receipt"]}'::jsonb;
$$;

CREATE TABLE seo.approval_lifecycle_policies (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    snapshot JSONB NOT NULL CHECK ((snapshot->>'contract_version'='LifecyclePolicy@1' AND snapshot ? 'policy_version') IS TRUE),
    requester_membership_revision INTEGER CHECK (requester_membership_revision > 0),
    PRIMARY KEY (site_id, approval_id),
    FOREIGN KEY (site_id, approval_id) REFERENCES seo.approvals(site_id,id)
);

INSERT INTO seo.approval_lifecycle_policies(site_id,approval_id,snapshot,requester_membership_revision)
SELECT a.site_id,a.id,seo.approval_lifecycle_policy_v1(),m.revision FROM seo.approvals a
LEFT JOIN seo.site_memberships m ON m.site_id=a.site_id AND m.account_id::text=a.record->'requester'->>'id'
AND a.record->'requester'->>'kind'='account' AND m.revoked_at IS NULL AND m.role IN ('site_owner','seo_requester')
AND m.updated_at<=a.created_at;

CREATE TABLE seo.approval_lifecycle_schedule (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    due_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id,approval_id),
    FOREIGN KEY (site_id,approval_id) REFERENCES seo.approvals(site_id,id)
);
CREATE INDEX seo_approval_lifecycle_due ON seo.approval_lifecycle_schedule(due_at,approval_id);
CREATE INDEX seo_approval_lifecycle_subject ON seo.approvals(site_id,proposal_type,proposal_id,created_at DESC,id DESC);
INSERT INTO seo.approval_lifecycle_schedule(site_id,approval_id,due_at)
SELECT site_id,id,LEAST(expires_at,clock_timestamp()) FROM seo.approvals WHERE status IN ('pending','approved');

CREATE FUNCTION seo.schedule_approval_lifecycle() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        INSERT INTO seo.approval_lifecycle_policies(site_id,approval_id,snapshot,requester_membership_revision)
        VALUES(NEW.site_id,NEW.id,seo.approval_lifecycle_policy_v1(),
            (SELECT revision FROM seo.site_memberships WHERE site_id=NEW.site_id
            AND account_id::text=NEW.record->'requester'->>'id' AND NEW.record->'requester'->>'kind'='account'
            AND revoked_at IS NULL AND role IN ('site_owner','seo_requester')));
        INSERT INTO seo.approval_lifecycle_schedule(site_id,approval_id,due_at)
        VALUES(NEW.site_id,NEW.id,LEAST(NEW.expires_at,clock_timestamp()));
    ELSIF NEW.status NOT IN ('pending','approved') THEN
        DELETE FROM seo.approval_lifecycle_schedule WHERE site_id=NEW.site_id AND approval_id=NEW.id;
    END IF;
    RETURN NULL;
END;
$$;
CREATE TRIGGER approval_lifecycle_schedule AFTER INSERT OR UPDATE OF status ON seo.approvals
    FOR EACH ROW EXECUTE FUNCTION seo.schedule_approval_lifecycle();

CREATE UNIQUE INDEX seo_approval_lifecycle_event_ref ON seo.approval_events(site_id,approval_id,version,id,event_type,actor_id);
CREATE TABLE seo.approval_lifecycle_receipts (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    approval_version INTEGER NOT NULL CHECK (approval_version>1),
    event_id UUID NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('withdrawn','revoked')),
    actor_id UUID NOT NULL,
    actor_ref TEXT GENERATED ALWAYS AS (actor_id::text) STORED,
    membership_role TEXT NOT NULL CHECK (membership_role IN ('site_owner','seo_requester','seo_approver')),
    membership_revision INTEGER NOT NULL CHECK (membership_revision>0),
    permission_policy TEXT NOT NULL,
    idempotency_key TEXT NOT NULL CHECK (idempotency_key ~ '^[a-zA-Z0-9_-]{8,128}$'),
    request_hash TEXT NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    review_note TEXT NOT NULL CHECK (char_length(review_note)<=500),
    PRIMARY KEY (site_id,idempotency_key),
    UNIQUE (site_id,approval_id,approval_version),
    FOREIGN KEY (site_id,approval_id,approval_version,event_id,action,actor_ref)
        REFERENCES seo.approval_events(site_id,approval_id,version,id,event_type,actor_id),
    FOREIGN KEY (site_id,actor_id) REFERENCES seo.site_memberships(site_id,account_id)
);

CREATE TABLE seo.approval_reapprovals (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    supersedes_approval_id UUID NOT NULL,
    parent_status TEXT NOT NULL CHECK (parent_status IN ('rejected','revoked','expired','stale','withdrawn')),
    parent_version INTEGER NOT NULL CHECK (parent_version>1),
    parent_content_hash TEXT NOT NULL CHECK (parent_content_hash ~ '^[0-9a-f]{64}$'),
    reason_code TEXT NOT NULL CHECK (reason_code<>''),
    review_note TEXT NOT NULL CHECK (char_length(review_note)<=500),
    PRIMARY KEY (site_id,approval_id),
    CHECK (approval_id<>supersedes_approval_id),
    FOREIGN KEY (site_id,approval_id) REFERENCES seo.approvals(site_id,id),
    FOREIGN KEY (site_id,supersedes_approval_id) REFERENCES seo.approvals(site_id,id)
);
CREATE INDEX seo_approval_reapprovals_parent ON seo.approval_reapprovals(site_id,supersedes_approval_id,approval_id);

CREATE TABLE seo.approval_preview_archives (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    preview_hash TEXT NOT NULL CHECK (preview_hash ~ '^[0-9a-f]{64}$'),
    record JSONB NOT NULL,
    PRIMARY KEY (site_id,approval_id),
    FOREIGN KEY (site_id,approval_id) REFERENCES seo.approvals(site_id,id)
);

CREATE TRIGGER approval_policy_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_lifecycle_policies
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_lifecycle_receipt_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_lifecycle_receipts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_reapproval_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_reapprovals
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_archive_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_preview_archives
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE OR REPLACE FUNCTION seo.validate_approval_state() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.status<>'pending' OR NEW.version<>1 OR NEW.execution_status<>'not_started' THEN
            RAISE EXCEPTION 'SEO approval must begin as pending' USING ERRCODE='55000';
        END IF;
    ELSIF (to_jsonb(NEW)-ARRAY['status','version','metadata_id','body_id','body_context_hash','enhancement_id']) IS DISTINCT FROM
          (to_jsonb(OLD)-ARRAY['status','version','metadata_id','body_id','body_context_hash','enhancement_id'])
        OR NEW.version<>OLD.version+1
        OR NOT ((OLD.status='pending' AND NEW.status IN ('approved','rejected','expired','stale','withdrawn'))
             OR (OLD.status='approved' AND NEW.status IN ('revoked','expired','stale'))) THEN
        RAISE EXCEPTION 'invalid SEO approval transition or contract rewrite' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION seo.validate_approval_event() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    parent seo.approvals%ROWTYPE;
    requester BOOLEAN;
BEGIN
    SELECT * INTO parent FROM seo.approvals WHERE site_id=NEW.site_id AND id=NEW.approval_id;
    requester := ((parent.record->'requester'->>'kind',parent.record->'requester'->>'id') IS NOT DISTINCT FROM (NEW.actor_kind,NEW.actor_id));
    IF NOT FOUND OR parent.status<>NEW.status OR parent.version<>NEW.version
        OR (NEW.event_type IN ('requested','withdrawn') AND NOT requester)
        OR (NEW.event_type='revoked' AND requester)
        OR (NEW.event_type IN ('approved','rejected') AND requester
            AND parent.record->'policy_snapshot'->>'requester_approver_separation'='true') THEN
        RAISE EXCEPTION 'SEO approval audit event does not match the current transition' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION seo.approval_decision_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.decision NOT IN ('approved','rejected') THEN
        RAISE EXCEPTION 'SEO revocation requires a lifecycle event' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER approval_decision_only BEFORE INSERT ON seo.approval_decisions
    FOR EACH ROW EXECUTE FUNCTION seo.approval_decision_only();

CREATE OR REPLACE FUNCTION seo.check_approval_commit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM seo.approval_events WHERE site_id=NEW.site_id AND approval_id=NEW.id
        AND version=NEW.version AND status=NEW.status)
    OR (NEW.status IN ('approved','rejected') AND NOT EXISTS (SELECT 1 FROM seo.approval_decisions
        WHERE site_id=NEW.site_id AND approval_id=NEW.id AND version=NEW.version))
    OR (NEW.status IN ('withdrawn','revoked') AND NOT EXISTS (SELECT 1 FROM seo.approval_lifecycle_receipts
        WHERE site_id=NEW.site_id AND approval_id=NEW.id AND approval_version=NEW.version AND action=NEW.status))
    OR (TG_OP='INSERT' AND (
        (SELECT count(*) FROM seo.approval_actions WHERE site_id=NEW.site_id AND approval_id=NEW.id)<>NEW.action_count
        OR (SELECT count(*) FROM seo.approval_dependencies WHERE site_id=NEW.site_id AND approval_id=NEW.id)<>NEW.dependency_count)) THEN
        RAISE EXCEPTION 'SEO approval requires its full scope and audit record' USING ERRCODE='55000';
    END IF;
    RETURN NULL;
END;
$$;
