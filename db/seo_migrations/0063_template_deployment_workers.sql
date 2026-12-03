ALTER TABLE seo.template_file_releases
    ADD UNIQUE (site_id,task_id,operation_id);

CREATE TABLE seo.template_deployment_workers (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    worker_id TEXT NOT NULL CHECK (worker_id ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    installation_id UUID NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('reserved','unapplied','applying','apply_unknown','applied',
        'restoring','restore_unknown','restore_rejected','restored','conflict','rejected','expired')),
    apply_attempts INTEGER NOT NULL DEFAULT 0 CHECK (apply_attempts >= 0),
    restore_attempts INTEGER NOT NULL DEFAULT 0 CHECK (restore_attempts >= 0),
    current_version TEXT NOT NULL DEFAULT '' CHECK (current_version = '' OR current_version ~ '^[a-f0-9]{64}$'),
    reason TEXT NOT NULL DEFAULT '',
    receipt JSONB,
    observed_at TIMESTAMPTZ,
    PRIMARY KEY(site_id,operation_id,worker_id),
    FOREIGN KEY(site_id,task_id,operation_id) REFERENCES seo.template_file_releases(site_id,task_id,operation_id)
);
CREATE INDEX seo_template_deployment_workers_task ON seo.template_deployment_workers(site_id,task_id);

CREATE TABLE seo.template_deployment_worker_events (
    sequence BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    worker_id TEXT NOT NULL,
    state TEXT NOT NULL,
    apply_attempts INTEGER NOT NULL,
    restore_attempts INTEGER NOT NULL,
    current_version TEXT NOT NULL,
    reason TEXT NOT NULL,
    receipt JSONB,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY(site_id,operation_id,worker_id) REFERENCES seo.template_deployment_workers(site_id,operation_id,worker_id)
);
CREATE INDEX seo_template_deployment_worker_events_operation ON seo.template_deployment_worker_events(site_id,operation_id,worker_id);
CREATE TRIGGER seo_template_deployment_worker_event_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_deployment_worker_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
