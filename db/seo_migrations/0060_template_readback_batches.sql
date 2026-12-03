CREATE TABLE seo.template_readback_batches (
    sequence BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('apply', 'restore')),
    stage_id UUID NOT NULL REFERENCES seo.task_stages(id),
    generation INTEGER NOT NULL CHECK (generation > 0),
    batch_number INTEGER NOT NULL CHECK (batch_number > 0),
    routes TEXT[] NOT NULL CHECK (cardinality(routes) BETWEEN 1 AND 12),
    binding_sha256 TEXT NOT NULL CHECK (binding_sha256 ~ '^[0-9a-f]{64}$'),
    receipt_sha256 TEXT NOT NULL CHECK (receipt_sha256 ~ '^[0-9a-f]{64}$'),
    evidence_sha256 TEXT NOT NULL CHECK (evidence_sha256 ~ '^[0-9a-f]{64}$'),
    result TEXT NOT NULL CHECK (result IN ('unavailable', 'mismatch', 'verified', 'conflict', 'authority_changed')),
    reason TEXT NOT NULL,
    failed_route TEXT NOT NULL CHECK (failed_route = '' OR failed_route = ANY(routes)),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    expires_at TIMESTAMPTZ NOT NULL,
    UNIQUE (site_id, operation_id, action, stage_id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id, operation_id, action) REFERENCES seo.template_dispatches(site_id,operation_id,action),
    CHECK (observed_at < expires_at),
    CHECK (result <> 'verified' OR failed_route = '')
);

CREATE INDEX seo_template_readback_batches_operation
    ON seo.template_readback_batches (site_id, operation_id, action, sequence);

CREATE TRIGGER seo_template_readback_batch_history
    BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_readback_batches
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
