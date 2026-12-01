ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE seo.tasks ADD CONSTRAINT tasks_kind_check
    CHECK (kind IN ('analysis', 'page_sync', 'gsc_sync', 'market_sync', 'page_proposal', 'material_analysis'));

CREATE TABLE seo.material_sets (
    site_id TEXT NOT NULL,
    id TEXT NOT NULL,
    source_task_id TEXT NOT NULL,
    report_id TEXT NOT NULL,
    report_version INTEGER NOT NULL,
    previous_id TEXT,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL CHECK (length(request_hash) = 64),
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    manifest JSONB NOT NULL,
    collection JSONB,
    analysis JSONB,
    qa JSONB,
    PRIMARY KEY (site_id, id),
    UNIQUE (site_id, idempotency_key),
    FOREIGN KEY (site_id, id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, source_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, report_id, report_version) REFERENCES seo.report_versions(site_id, report_id, version),
    FOREIGN KEY (site_id, previous_id) REFERENCES seo.material_sets(site_id, id),
    CHECK (analysis IS NULL OR collection IS NOT NULL),
    CHECK (qa IS NULL OR (analysis IS NOT NULL AND qa->>'analysis_hash' = analysis->>'content_hash'))
);
CREATE INDEX seo_material_sets_list ON seo.material_sets(site_id, created_at DESC, id DESC);

CREATE TABLE seo.material_versions (
    site_id TEXT NOT NULL,
    id TEXT NOT NULL CHECK (length(id) = 64),
    first_task_id TEXT NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, id),
    FOREIGN KEY (site_id, first_task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.material_set_versions (
    site_id TEXT NOT NULL,
    set_id TEXT NOT NULL,
    version_id TEXT NOT NULL,
    ordinal INTEGER NOT NULL CHECK (ordinal > 0),
    PRIMARY KEY (site_id, set_id, version_id),
    UNIQUE (site_id, set_id, ordinal),
    FOREIGN KEY (site_id, set_id) REFERENCES seo.material_sets(site_id, id),
    FOREIGN KEY (site_id, version_id) REFERENCES seo.material_versions(site_id, id)
);
