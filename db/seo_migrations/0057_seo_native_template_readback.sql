CREATE TABLE seo.template_native_readback_observations (
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    stage_id UUID NOT NULL REFERENCES seo.task_stages(id),
    result TEXT NOT NULL CHECK (result IN ('unavailable','mismatch','verified','conflict','authority_changed')),
    reason TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,operation_id,stage_id),
    FOREIGN KEY (site_id,operation_id) REFERENCES seo.template_native_releases(site_id,operation_id)
);

CREATE TRIGGER seo_template_native_readback_history
    BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_native_readback_observations
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
