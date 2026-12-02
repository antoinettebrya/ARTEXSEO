CREATE TABLE seo.release_monitor_schedules (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    hours_after INTEGER NOT NULL CHECK (hours_after IN (0,24,168,672)),
    due_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id,operation_id,hours_after),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_operations(site_id,id)
);
CREATE INDEX release_monitor_due ON seo.release_monitor_schedules(due_at);
CREATE TRIGGER release_monitor_schedules_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_monitor_schedules
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_monitor_runs (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    hours_after INTEGER NOT NULL,
    PRIMARY KEY (site_id,task_id),
    UNIQUE (site_id,operation_id,hours_after),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,operation_id,hours_after) REFERENCES seo.release_monitor_schedules(site_id,operation_id,hours_after)
);
CREATE TRIGGER release_monitor_runs_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_monitor_runs
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_monitor_observations (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    hours_after INTEGER NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    page_id TEXT,
    page_version_id TEXT,
    replan_ready BOOLEAN NOT NULL,
    PRIMARY KEY (site_id,operation_id,hours_after),
    CHECK ((page_id IS NULL)=(page_version_id IS NULL)),
    CHECK (NOT replan_ready OR page_id IS NOT NULL),
    FOREIGN KEY (site_id,operation_id,hours_after) REFERENCES seo.release_monitor_schedules(site_id,operation_id,hours_after),
    FOREIGN KEY (site_id,page_id,page_version_id) REFERENCES seo.page_versions(site_id,page_id,id)
);
CREATE TRIGGER release_monitor_observations_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_monitor_observations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_monitor_replans (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    hours_after INTEGER NOT NULL,
    task_id TEXT NOT NULL,
    PRIMARY KEY (site_id,operation_id),
    UNIQUE (site_id,task_id),
    FOREIGN KEY (site_id,operation_id,hours_after) REFERENCES seo.release_monitor_observations(site_id,operation_id,hours_after),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.autonomous_content_runs(site_id,task_id)
);
CREATE TRIGGER release_monitor_replans_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_monitor_replans
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
