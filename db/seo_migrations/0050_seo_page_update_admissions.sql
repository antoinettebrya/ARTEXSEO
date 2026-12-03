CREATE TABLE seo.page_update_admissions (
    site_id TEXT NOT NULL,
    id UUID NOT NULL,
    task_id TEXT NOT NULL,
    policy_revision INTEGER NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    object_type TEXT NOT NULL,
    object_id BIGINT NOT NULL,
    opportunity_revision INTEGER NOT NULL,
    quota_day DATE NOT NULL,
    timezone TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,task_id),
    UNIQUE (site_id,connection_id,object_type,object_id,opportunity_revision),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.page_operation_policies(site_id,revision),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision),
    FOREIGN KEY (site_id,connection_id,object_type,object_id,opportunity_revision)
        REFERENCES seo.page_optimization_opportunities(site_id,connection_id,object_type,object_id,revision)
);
CREATE INDEX seo_page_update_quota ON seo.page_update_admissions(site_id,quota_day,timezone);
CREATE TRIGGER seo_page_update_admission_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.page_update_admissions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.page_update_deferrals (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    object_type TEXT NOT NULL,
    object_id BIGINT NOT NULL,
    opportunity_revision INTEGER NOT NULL,
    reason TEXT NOT NULL,
    next_at TIMESTAMPTZ NOT NULL,
    checked_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,connection_id,object_type,object_id,opportunity_revision),
    FOREIGN KEY (site_id,connection_id,object_type,object_id,opportunity_revision)
        REFERENCES seo.page_optimization_opportunities(site_id,connection_id,object_type,object_id,revision)
);

ALTER TABLE seo.release_operations
    DROP CONSTRAINT release_operations_target_path_check,
    ADD CONSTRAINT release_operations_target_path_check CHECK (
        CASE WHEN target_path='/' THEN (
            action IN ('update_published_post','restore_release_update')
            AND convert_from(payload,'UTF8')::jsonb @>
                '{"contract_version":"WordPressPublish@3","path":"/","grant":{"remote_object_type":"page"}}'::jsonb
            AND (convert_from(payload,'UTF8')::jsonb#>>'{grant,page_update_admission_id}')
                ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        ) IS TRUE
        ELSE length(target_path)<=161 AND target_path ~ '^/[a-z0-9]+([a-z0-9-]*[a-z0-9])?(/[a-z0-9]+([a-z0-9-]*[a-z0-9])?)*/?$'
        END
    );
