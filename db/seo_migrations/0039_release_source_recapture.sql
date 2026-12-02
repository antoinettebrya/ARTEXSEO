CREATE TABLE seo.release_source_recaptures (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    page_id TEXT NOT NULL,
    page_version_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    captured_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id,task_id),
    FOREIGN KEY (site_id,task_id,approval_id) REFERENCES seo.autonomous_approvals(site_id,task_id,id),
    FOREIGN KEY (site_id,page_id,page_version_id) REFERENCES seo.page_versions(site_id,page_id,id),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);
CREATE TRIGGER release_source_recapture_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.release_source_recaptures
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
