CREATE UNIQUE INDEX seo_approval_execution_authorization ON seo.approval_events(site_id,approval_id,version,status);

CREATE TABLE seo.approval_executions (
    site_id TEXT NOT NULL,
    id UUID NOT NULL,
    approval_id UUID NOT NULL,
    approval_version INTEGER NOT NULL CHECK (approval_version>1),
    authorization_status TEXT GENERATED ALWAYS AS ('approved'::text) STORED,
    operator_id UUID NOT NULL,
    status TEXT NOT NULL DEFAULT 'claimed' CHECK (status IN ('claimed','simulated','blocked','reconciliation_required')),
    version INTEGER NOT NULL DEFAULT 1 CHECK (version>0),
    fencing_token INTEGER NOT NULL DEFAULT 0 CHECK (fencing_token>=0),
    lease_expires_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,approval_id,approval_version),
    FOREIGN KEY (site_id,approval_id,approval_version,authorization_status)
        REFERENCES seo.approval_events(site_id,approval_id,version,status),
    FOREIGN KEY (site_id,operator_id) REFERENCES seo.site_memberships(site_id,account_id),
    CHECK ((record->>'contract_version'='ExecutionReceipt@1' AND record->>'mode'='simulation'
        AND record->>'execution_id'=id::text AND record->>'site_id'=site_id
        AND record->>'approval_id'=approval_id::text AND record->>'approval_version'=approval_version::text
        AND record->'operator'->>'account_id'=operator_id::text AND record->>'plan_hash' ~ '^[0-9a-f]{64}$') IS TRUE),
    CHECK (lease_expires_at IS NULL OR (status='claimed' AND fencing_token>0))
);
CREATE INDEX seo_approval_execution_due ON seo.approval_executions((COALESCE(lease_expires_at,created_at)),site_id,id)
    WHERE status='claimed';

CREATE TABLE seo.approval_execution_attempts (
    site_id TEXT NOT NULL,
    execution_id UUID NOT NULL,
    fencing_token INTEGER NOT NULL CHECK (fencing_token>0),
    claimed_at TIMESTAMPTZ NOT NULL,
    lease_expires_at TIMESTAMPTZ NOT NULL CHECK (lease_expires_at>claimed_at),
    PRIMARY KEY (site_id,execution_id,fencing_token),
    FOREIGN KEY (site_id,execution_id) REFERENCES seo.approval_executions(site_id,id)
);

CREATE TABLE seo.approval_execution_events (
    site_id TEXT NOT NULL,
    execution_id UUID NOT NULL,
    version INTEGER NOT NULL CHECK (version>0),
    status TEXT NOT NULL CHECK (status IN ('claimed','simulated','blocked','reconciliation_required')),
    fencing_token INTEGER NOT NULL CHECK (fencing_token>=0),
    event_type TEXT NOT NULL CHECK (event_type IN ('admitted','attempt_leased','readback')),
    actor_id UUID,
    reason_code TEXT NOT NULL CHECK (reason_code<>''),
    observations JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(observations)='array'),
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id,execution_id,version),
    UNIQUE (site_id,execution_id,version,status),
    FOREIGN KEY (site_id,execution_id) REFERENCES seo.approval_executions(site_id,id),
    FOREIGN KEY (site_id,actor_id) REFERENCES seo.site_memberships(site_id,account_id)
);

CREATE TABLE seo.approval_execution_requests (
    site_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL CHECK (idempotency_key ~ '^[a-zA-Z0-9_-]{8,128}$'),
    request_hash TEXT NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    execution_id UUID NOT NULL,
    execution_version INTEGER NOT NULL,
    PRIMARY KEY (site_id,idempotency_key),
    FOREIGN KEY (site_id,execution_id,execution_version) REFERENCES seo.approval_execution_events(site_id,execution_id,version)
);

CREATE TABLE seo.approval_execution_receipts (
    site_id TEXT NOT NULL,
    execution_id UUID NOT NULL,
    execution_version INTEGER NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('simulated','blocked')),
    id UUID NOT NULL UNIQUE,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id,execution_id),
    FOREIGN KEY (site_id,execution_id,execution_version,status)
        REFERENCES seo.approval_execution_events(site_id,execution_id,version,status),
    CHECK ((record->>'contract_version'='ExecutionReceipt@1' AND record->>'receipt_id'=id::text
        AND record->>'execution_id'=execution_id::text AND record->>'execution_version'=execution_version::text
        AND record->>'status'=status AND record->>'mode'='simulation') IS TRUE)
);

CREATE TABLE seo.approval_simulation_reservations (
    site_id TEXT NOT NULL,
    path TEXT NOT NULL CHECK (left(path,1)='/'),
    execution_id UUID NOT NULL,
    PRIMARY KEY (site_id,path),
    FOREIGN KEY (site_id,execution_id) REFERENCES seo.approval_executions(site_id,id)
);
CREATE INDEX seo_approval_simulation_reservation_execution ON seo.approval_simulation_reservations(site_id,execution_id);

-- Simulated target contents live apart from SEO page observations and CMS data.
-- No row for a source version represents its pinned fixture baseline (version 0).
CREATE TABLE seo.approval_simulation_objects (
    site_id TEXT NOT NULL,
    path TEXT NOT NULL CHECK (left(path,1)='/'),
    source_version TEXT NOT NULL CHECK (source_version<>''),
    version INTEGER NOT NULL CHECK (version>0),
    execution_id UUID NOT NULL,
    fencing_token INTEGER NOT NULL,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='array'),
    PRIMARY KEY (site_id,path,source_version),
    FOREIGN KEY (site_id,execution_id,fencing_token) REFERENCES seo.approval_execution_attempts(site_id,execution_id,fencing_token)
);

CREATE FUNCTION seo.guard_approval_simulation_effect() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM seo.approval_executions x
        JOIN seo.approvals a ON (a.site_id,a.id)=(x.site_id,x.approval_id)
        JOIN seo.approval_simulation_reservations r ON (r.site_id,r.execution_id)=(x.site_id,x.id)
        CROSS JOIN LATERAL jsonb_array_elements(x.record->'targets') AS t(target)
        WHERE (x.site_id,x.id,x.fencing_token)=(NEW.site_id,NEW.execution_id,NEW.fencing_token)
        AND r.path=NEW.path AND t.target->>'path'=NEW.path AND t.target->>'source_version'=NEW.source_version
        AND (t.target->>'expected_version')::integer+1=NEW.version
        AND x.status='claimed' AND x.lease_expires_at>clock_timestamp()
        AND a.status='approved' AND a.version=x.approval_version AND a.expires_at>clock_timestamp()
    ) THEN
        RAISE EXCEPTION 'SEO simulation requires an active reservation and authorized lease' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER approval_simulation_effect_guard BEFORE INSERT ON seo.approval_simulation_objects
    FOR EACH ROW EXECUTE FUNCTION seo.guard_approval_simulation_effect();

CREATE FUNCTION seo.guard_approval_execution() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.status<>'claimed' OR NEW.version<>1 OR NEW.fencing_token<>0 OR NEW.lease_expires_at IS NOT NULL
            OR NOT EXISTS (SELECT 1 FROM seo.approvals WHERE (site_id,id,version,status)=
                (NEW.site_id,NEW.approval_id,NEW.approval_version,'approved'))
            OR NOT EXISTS (SELECT 1 FROM seo.approval_decision_receipts WHERE (site_id,approval_id,approval_version)=
                (NEW.site_id,NEW.approval_id,NEW.approval_version)) THEN
            RAISE EXCEPTION 'SEO simulation requires a current human approval' USING ERRCODE='55000';
        END IF;
    ELSIF (to_jsonb(NEW)-ARRAY['status','version','fencing_token','lease_expires_at','authorization_status']) IS DISTINCT FROM
          (to_jsonb(OLD)-ARRAY['status','version','fencing_token','lease_expires_at','authorization_status'])
        OR NEW.version<>OLD.version+1
        OR OLD.status NOT IN ('claimed','reconciliation_required')
        OR (NEW.fencing_token<>OLD.fencing_token AND NOT (OLD.status='claimed' AND NEW.status='claimed'
            AND NEW.fencing_token=OLD.fencing_token+1 AND NEW.lease_expires_at IS NOT NULL))
        OR (NEW.fencing_token=OLD.fencing_token AND NEW.lease_expires_at IS NOT NULL) THEN
        RAISE EXCEPTION 'invalid SEO simulation transition' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER approval_execution_state BEFORE INSERT OR UPDATE ON seo.approval_executions
    FOR EACH ROW EXECUTE FUNCTION seo.guard_approval_execution();

CREATE FUNCTION seo.check_approval_execution_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM seo.approval_execution_events WHERE (site_id,execution_id,version,status,fencing_token)=
        (NEW.site_id,NEW.id,NEW.version,NEW.status,NEW.fencing_token))
        OR (NEW.lease_expires_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM seo.approval_execution_attempts
            WHERE (site_id,execution_id,fencing_token,lease_expires_at)=(NEW.site_id,NEW.id,NEW.fencing_token,NEW.lease_expires_at)))
        OR (NEW.status IN ('simulated','blocked') AND NOT EXISTS (SELECT 1 FROM seo.approval_execution_receipts
            WHERE (site_id,execution_id,execution_version,status)=(NEW.site_id,NEW.id,NEW.version,NEW.status))) THEN
        RAISE EXCEPTION 'SEO simulation requires an audit trail and final receipt' USING ERRCODE='55000';
    END IF;
    RETURN NULL;
END;
$$;
CREATE CONSTRAINT TRIGGER approval_execution_audit AFTER INSERT OR UPDATE ON seo.approval_executions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION seo.check_approval_execution_audit();

CREATE FUNCTION seo.guard_approval_execution_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM seo.approval_executions WHERE (site_id,id,version,status,fencing_token)=
        (NEW.site_id,NEW.execution_id,NEW.version,NEW.status,NEW.fencing_token)
        AND (NEW.event_type <> 'admitted' OR (NEW.version=1 AND NEW.actor_id=operator_id))
        AND (NEW.event_type <> 'attempt_leased' OR (lease_expires_at IS NOT NULL AND NEW.actor_id IS NULL))) THEN
        RAISE EXCEPTION 'SEO simulation audit must match the current transition' USING ERRCODE='55000';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER approval_execution_event_state BEFORE INSERT ON seo.approval_execution_events
    FOR EACH ROW EXECUTE FUNCTION seo.guard_approval_execution_event();

CREATE TRIGGER approval_execution_keep BEFORE DELETE OR TRUNCATE ON seo.approval_executions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_execution_attempts_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_execution_attempts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_execution_events_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_execution_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_execution_requests_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_execution_requests
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER approval_execution_receipts_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_execution_receipts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
