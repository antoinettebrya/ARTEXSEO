CREATE TABLE seo.cms_write_pilot (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    site_id text NOT NULL,
    connection_id uuid NOT NULL,
    remote_identity text NOT NULL,
    policy_hash text NOT NULL CHECK (policy_hash ~ '^[0-9a-f]{64}$'),
    record jsonb NOT NULL CHECK (jsonb_typeof(record)='object'),
    FOREIGN KEY (site_id,connection_id,remote_identity) REFERENCES seo.cms_connections(site_id,id,remote_identity)
);

CREATE TABLE seo.cms_objects (
    site_id text NOT NULL,
    connection_id uuid NOT NULL,
    remote_identity text NOT NULL,
    object_type text NOT NULL CHECK (object_type IN ('post','page','media')),
    remote_object_id bigint NOT NULL CHECK (remote_object_id > 0),
    source_path text NOT NULL CHECK (source_path LIKE '/%'),
    page_id text,
    created_at timestamptz NOT NULL,
    PRIMARY KEY (site_id,connection_id,object_type,remote_object_id),
    UNIQUE (site_id,connection_id,object_type,source_path),
    FOREIGN KEY (site_id,connection_id,remote_identity) REFERENCES seo.cms_connections(site_id,id,remote_identity)
);

CREATE TABLE seo.cms_object_versions (
    site_id text NOT NULL,
    connection_id uuid NOT NULL,
    object_type text NOT NULL,
    remote_object_id bigint NOT NULL,
    remote_version text NOT NULL CHECK (remote_version ~ '^[0-9a-f]{64}$'),
    remote_modified_gmt text NOT NULL,
    remote_revision_id bigint CHECK (remote_revision_id > 0),
    observed_at timestamptz NOT NULL,
    record jsonb NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,connection_id,object_type,remote_object_id,remote_version),
    FOREIGN KEY (site_id,connection_id,object_type,remote_object_id)
        REFERENCES seo.cms_objects(site_id,connection_id,object_type,remote_object_id)
);

CREATE TABLE seo.cms_executions (
    site_id text NOT NULL,
    id uuid NOT NULL,
    approval_id uuid NOT NULL,
    approval_version integer NOT NULL,
    approved_status text NOT NULL DEFAULT 'approved' CHECK (approved_status='approved'),
    connection_id uuid NOT NULL,
    remote_identity text NOT NULL,
    connection_revision integer NOT NULL,
    operator_id uuid NOT NULL,
    operation text NOT NULL CHECK (operation IN ('apply','restore')),
    parent_id uuid,
    source_path text NOT NULL CHECK (source_path LIKE '/%'),
    action_count integer NOT NULL CHECK (action_count BETWEEN 1 AND 6),
    status text NOT NULL DEFAULT 'claimed' CHECK (status IN ('claimed','dispatching','unknown','partial','verified','conflict','blocked','failed')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    fence integer NOT NULL DEFAULT 0 CHECK (fence BETWEEN 0 AND 5),
    lease_expires_at timestamptz,
    created_at timestamptz NOT NULL,
    record jsonb NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,id),
    FOREIGN KEY (site_id,approval_id,approval_version,approved_status)
        REFERENCES seo.approval_events(site_id,approval_id,version,status),
    FOREIGN KEY (site_id,connection_id,remote_identity) REFERENCES seo.cms_connections(site_id,id,remote_identity),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision),
    FOREIGN KEY (site_id,operator_id) REFERENCES seo.site_memberships(site_id,account_id),
    FOREIGN KEY (site_id,parent_id) REFERENCES seo.cms_executions(site_id,id),
    CHECK ((operation='apply' AND parent_id IS NULL) OR (operation='restore' AND parent_id IS NOT NULL AND parent_id<>id)),
    CHECK ((status='dispatching') = (lease_expires_at IS NOT NULL))
);
CREATE UNIQUE INDEX cms_approved_execution_once ON seo.cms_executions(site_id,approval_id,approval_version) WHERE operation='apply';
CREATE UNIQUE INDEX cms_restore_once ON seo.cms_executions(site_id,parent_id) WHERE operation='restore';
CREATE UNIQUE INDEX cms_execution_open_path ON seo.cms_executions(site_id,source_path) WHERE status IN ('claimed','dispatching','unknown','partial');
CREATE INDEX cms_execution_daily ON seo.cms_executions(site_id,created_at);
CREATE INDEX cms_execution_queue ON seo.cms_executions(status,created_at,site_id,id) WHERE status IN ('claimed','dispatching');

CREATE TABLE seo.cms_execution_events (
    site_id text NOT NULL,
    execution_id uuid NOT NULL,
    version integer NOT NULL,
    status text NOT NULL,
    fence integer NOT NULL,
    reason text NOT NULL CHECK (reason <> ''),
    created_at timestamptz NOT NULL,
    details jsonb NOT NULL CHECK (jsonb_typeof(details)='object'),
    PRIMARY KEY (site_id,execution_id,version),
    UNIQUE (site_id,execution_id,version,status),
    FOREIGN KEY (site_id,execution_id) REFERENCES seo.cms_executions(site_id,id)
);

CREATE TABLE seo.cms_execution_requests (
    site_id text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash text NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    execution_id uuid NOT NULL,
    version integer NOT NULL,
    PRIMARY KEY (site_id,idempotency_key),
    FOREIGN KEY (site_id,execution_id,version) REFERENCES seo.cms_execution_events(site_id,execution_id,version)
);

CREATE TABLE seo.cms_execution_receipts (
    site_id text NOT NULL,
    execution_id uuid NOT NULL,
    version integer NOT NULL,
    status text NOT NULL CHECK (status IN ('verified','partial','conflict','unknown','blocked','failed')),
    record jsonb NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,execution_id,version),
    FOREIGN KEY (site_id,execution_id,version,status) REFERENCES seo.cms_execution_events(site_id,execution_id,version,status)
);

CREATE FUNCTION seo.guard_cms_execution() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.version<>1 OR NEW.fence<>0 OR NEW.status<>'claimed' OR NOT EXISTS (
            SELECT 1 FROM seo.approvals a JOIN seo.approval_decisions d
                ON (d.site_id,d.approval_id,d.version)=(a.site_id,a.id,a.version)
            JOIN seo.approval_decision_receipts dr ON dr.decision_id=d.id
            WHERE (a.site_id,a.id,a.version)=(NEW.site_id,NEW.approval_id,NEW.approval_version)
                AND a.status='approved' AND a.expires_at>clock_timestamp() AND d.decision='approved'
        ) THEN RAISE EXCEPTION 'CMS claim needs current approval and personal decision'; END IF;
        IF NEW.operation='restore' AND NOT EXISTS (
            SELECT 1 FROM seo.cms_executions x WHERE (x.site_id,x.id)=(NEW.site_id,NEW.parent_id)
                AND (x.approval_id,x.approval_version,x.connection_id,x.remote_identity,x.source_path) =
                    (NEW.approval_id,NEW.approval_version,NEW.connection_id,NEW.remote_identity,NEW.source_path)
                AND x.operation='apply' AND x.status='verified'
        ) THEN RAISE EXCEPTION 'CMS restoration needs prior verified execution'; END IF;
    ELSE
        IF (to_jsonb(NEW)-ARRAY['version','status','fence','lease_expires_at']) IS DISTINCT FROM
            (to_jsonb(OLD)-ARRAY['version','status','fence','lease_expires_at'])
            OR NEW.version<>OLD.version+1
            OR NOT (
                (OLD.status='claimed' AND NEW.status='dispatching' AND NEW.fence=OLD.fence+1
                    AND NEW.lease_expires_at>clock_timestamp())
                OR (OLD.status='claimed' AND NEW.status='blocked' AND NEW.fence=OLD.fence)
                OR (OLD.status IN ('dispatching','unknown','partial') AND NEW.status IN
                    ('unknown','partial','verified','conflict','blocked','failed') AND NEW.fence=OLD.fence)
            ) THEN RAISE EXCEPTION 'invalid CMS execution transition'; END IF;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER cms_execution_update BEFORE INSERT OR UPDATE ON seo.cms_executions
    FOR EACH ROW EXECUTE FUNCTION seo.guard_cms_execution();

CREATE FUNCTION seo.check_cms_execution_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM seo.cms_execution_events e
        WHERE (e.site_id,e.execution_id,e.version,e.status,e.fence)=(NEW.site_id,NEW.id,NEW.version,NEW.status,NEW.fence))
        OR (NEW.status NOT IN ('claimed','dispatching') AND NOT EXISTS (
            SELECT 1 FROM seo.cms_execution_receipts r
            WHERE (r.site_id,r.execution_id,r.version,r.status)=(NEW.site_id,NEW.id,NEW.version,NEW.status))) THEN
        RAISE EXCEPTION 'missing CMS audit event or receipt';
    END IF;
    RETURN NULL;
END;
$$;
CREATE CONSTRAINT TRIGGER cms_execution_audit AFTER INSERT OR UPDATE ON seo.cms_executions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION seo.check_cms_execution_audit();

CREATE TRIGGER cms_objects_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_objects
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER cms_versions_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_object_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER cms_execution_keep BEFORE DELETE OR TRUNCATE ON seo.cms_executions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER cms_execution_events_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_execution_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER cms_execution_requests_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_execution_requests
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
CREATE TRIGGER cms_execution_receipts_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_execution_receipts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
