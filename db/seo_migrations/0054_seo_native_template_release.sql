CREATE TABLE seo.template_native_releases (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('apply','restore')),
    operation_id UUID NOT NULL UNIQUE,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,action),
    UNIQUE (site_id,operation_id),
    FOREIGN KEY (site_id,task_id,revision) REFERENCES seo.template_candidates(site_id,task_id,revision)
);
CREATE TRIGGER seo_template_native_release_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_native_releases
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_native_release_events (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    event TEXT NOT NULL CHECK (event IN ('delivery_unknown','readback_pending','verified','restored','conflict')),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,operation_id,event),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.template_native_releases(site_id,operation_id)
);
CREATE TRIGGER seo_template_native_release_event_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_native_release_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
