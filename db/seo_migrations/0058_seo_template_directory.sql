CREATE TABLE seo.template_directory_objects (
    site_id TEXT NOT NULL,
    connection_id UUID NOT NULL,
    connection_revision INTEGER NOT NULL,
    policy_revision INTEGER NOT NULL,
    object_key TEXT NOT NULL CHECK (object_key ~ '^[0-9a-f]{64}$'),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    basis_hash TEXT NOT NULL CHECK (basis_hash ~ '^[0-9a-f]{64}$'),
    state TEXT NOT NULL CHECK (state IN ('ready','waiting_evidence','waiting_impact_limit','out_of_scope')),
    valid_until TIMESTAMPTZ NOT NULL,
    retry_at TIMESTAMPTZ,
    retry_reason TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (site_id,connection_id,connection_revision,policy_revision,object_key),
    FOREIGN KEY (site_id,policy_revision) REFERENCES seo.template_discovery_policies(site_id,revision),
    FOREIGN KEY (site_id,connection_id,connection_revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
);
CREATE INDEX seo_template_directory_ready ON seo.template_directory_objects(site_id,connection_id,connection_revision,policy_revision,valid_until)
    WHERE state='ready';
CREATE INDEX seo_template_directory_run_object ON seo.template_implementation_runs(site_id,policy_revision,(record#>>'{impact,object_key}'))
    WHERE record ? 'impact';
