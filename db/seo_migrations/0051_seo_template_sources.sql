CREATE TABLE seo.template_discovery_policies (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    revision INTEGER NOT NULL CHECK (revision > 0),
    actor_id UUID NOT NULL REFERENCES seo.accounts(id),
    membership_revision INTEGER NOT NULL CHECK (membership_revision > 0),
    settings JSONB NOT NULL CHECK (jsonb_typeof(settings)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,revision)
);
CREATE TRIGGER seo_template_discovery_policy_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_discovery_policies
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_source_versions (
    site_id TEXT NOT NULL,
    id UUID NOT NULL,
    task_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    policy_revision INTEGER NOT NULL,
    route TEXT NOT NULL,
    status TEXT NOT NULL,
    reason TEXT NOT NULL,
    digest TEXT,
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,task_id,route),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.template_discovery_policies(site_id,revision),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);
CREATE INDEX seo_template_source_route_history ON seo.template_source_versions(site_id,connection_id,route,observed_at DESC);
CREATE TRIGGER seo_template_source_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_source_versions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_route_states (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    policy_revision INTEGER NOT NULL,
    route TEXT NOT NULL,
    latest_version UUID NOT NULL,
    latest_confirmed_version UUID,
    next_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (site_id,connection_id,route),
    FOREIGN KEY (site_id,latest_version) REFERENCES seo.template_source_versions(site_id,id),
    FOREIGN KEY (site_id,latest_confirmed_version) REFERENCES seo.template_source_versions(site_id,id),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.template_discovery_policies(site_id,revision),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);
CREATE INDEX seo_template_routes_due ON seo.template_route_states(site_id,connection_id,next_at);
CREATE TABLE seo.template_source_impacts (
    site_id TEXT NOT NULL,
    version_id UUID NOT NULL,
    route TEXT NOT NULL,
    source_id TEXT NOT NULL,
    source_kind TEXT NOT NULL,
    source_revision TEXT NOT NULL,
    PRIMARY KEY (site_id,version_id,source_id),
    FOREIGN KEY (site_id,version_id) REFERENCES seo.template_source_versions(site_id,id)
);
CREATE INDEX seo_template_impacts_source ON seo.template_source_impacts(site_id,source_id,route);
CREATE TRIGGER seo_template_impacts_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_source_impacts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

ALTER TABLE seo.page_catalog_runs DROP CONSTRAINT page_catalog_runs_kind_check,
    ADD CONSTRAINT page_catalog_runs_kind_check CHECK (kind IN ('inventory','check','template'));
ALTER TABLE seo.page_catalog_runs ALTER COLUMN policy_revision DROP NOT NULL;
ALTER TABLE seo.page_catalog_runs ADD COLUMN template_policy_revision INTEGER;
ALTER TABLE seo.page_catalog_runs ADD CONSTRAINT seo_template_policy_link
    FOREIGN KEY (site_id,template_policy_revision) REFERENCES seo.template_discovery_policies(site_id,revision);
ALTER TABLE seo.page_catalog_runs ADD CONSTRAINT seo_template_catalog_run_policy CHECK (
    (kind='template' AND policy_revision IS NULL AND template_policy_revision IS NOT NULL)
 OR (kind<>'template' AND policy_revision IS NOT NULL AND template_policy_revision IS NULL)
);
