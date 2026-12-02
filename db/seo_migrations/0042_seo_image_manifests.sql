CREATE TABLE seo.image_manifests (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    sha256 TEXT NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id,approval_id) REFERENCES seo.autonomous_approvals(site_id,task_id,id)
);
CREATE TRIGGER image_manifest_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.image_manifests
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
