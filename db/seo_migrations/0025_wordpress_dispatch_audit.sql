CREATE TABLE seo.cms_execution_dispatches (
    site_id text NOT NULL,
    execution_id uuid NOT NULL,
    version integer NOT NULL,
    status text NOT NULL DEFAULT 'dispatching' CHECK (status='dispatching'),
    fencing_token integer NOT NULL CHECK (fencing_token BETWEEN 1 AND 5),
    request_started_at timestamptz NOT NULL,
    response_received_at timestamptz,
    response_status integer NOT NULL CHECK (response_status=0 OR response_status BETWEEN 100 AND 599),
    PRIMARY KEY (site_id,execution_id,fencing_token),
    FOREIGN KEY (site_id,execution_id,version,status)
        REFERENCES seo.cms_execution_events(site_id,execution_id,version,status),
    CHECK ((response_status=0)=(response_received_at IS NULL)),
    CHECK (response_received_at IS NULL OR response_received_at>=request_started_at)
);

CREATE TRIGGER cms_execution_dispatches_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_execution_dispatches
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
