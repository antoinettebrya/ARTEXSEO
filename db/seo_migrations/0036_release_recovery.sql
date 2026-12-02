ALTER TABLE seo.task_stages
    DROP CONSTRAINT task_stages_revision_check,
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE WHEN stage_type IN ('release','monitor') THEN 5 ELSE 3 END
    );

CREATE TABLE seo.host_stage_retries (
    stage_id UUID PRIMARY KEY REFERENCES seo.task_stages(id),
    ready_at TIMESTAMPTZ NOT NULL,
    category TEXT NOT NULL,
    reason TEXT NOT NULL
);
CREATE INDEX host_stage_retries_ready ON seo.host_stage_retries(ready_at);
CREATE TRIGGER host_stage_retries_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.host_stage_retries
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

ALTER TABLE seo.release_execution_events
    DROP CONSTRAINT release_execution_events_event_check,
    ADD CONSTRAINT release_execution_events_event_check CHECK (
        event IN ('reserved','dispatch','denied','revoked','not_executed','delivery_unknown','readback_pending','conflict','verified','restored')
    );

CREATE TABLE seo.release_send_evidence (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    claim_hash TEXT NOT NULL CHECK (claim_hash ~ '^[0-9a-f]{64}$'),
    started_at TIMESTAMPTZ NOT NULL,
    window_end TIMESTAMPTZ NOT NULL CHECK (window_end>started_at),
    PRIMARY KEY (site_id,operation_id),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_operations(site_id,id)
);
CREATE TRIGGER release_send_evidence_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_send_evidence
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_restore_holds (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    budget_day DATE NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id,operation_id),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_operations(site_id,id)
);
CREATE INDEX release_restore_holds_daily ON seo.release_restore_holds(site_id,budget_day);
CREATE TRIGGER release_restore_holds_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_restore_holds
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_restore_settlements (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    settled_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    outcome TEXT NOT NULL CHECK (outcome IN ('consumed','released','expired')),
    PRIMARY KEY (site_id,operation_id),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.release_restore_holds(site_id,operation_id)
);
CREATE TRIGGER release_restore_settlements_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_restore_settlements
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.release_monitor_admission_attempts (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    hours_after INTEGER NOT NULL,
    replan BOOLEAN NOT NULL,
    attempt INTEGER NOT NULL CHECK (attempt>0),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    next_attempt_at TIMESTAMPTZ,
    reason TEXT NOT NULL,
    PRIMARY KEY (site_id,operation_id,hours_after,replan,attempt),
    FOREIGN KEY (site_id,operation_id,hours_after) REFERENCES seo.release_monitor_schedules(site_id,operation_id,hours_after)
);
CREATE TRIGGER release_monitor_admission_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_monitor_admission_attempts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
