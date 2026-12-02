CREATE TABLE seo.image_media_receipts (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    asset_id UUID NOT NULL,
    operation_id UUID NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    verified_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,asset_id),
    UNIQUE (site_id,operation_id),
    FOREIGN KEY (site_id,task_id,approval_id) REFERENCES seo.autonomous_approvals(site_id,task_id,id),
    FOREIGN KEY (site_id,asset_id) REFERENCES seo.image_assets(site_id,id),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);
CREATE TRIGGER image_media_receipt_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.image_media_receipts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
