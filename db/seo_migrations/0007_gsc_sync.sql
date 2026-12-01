ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE seo.tasks ADD CONSTRAINT tasks_kind_check CHECK (kind IN ('analysis','page_sync','gsc_sync'));

CREATE TABLE seo.gsc_versions (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    query_key TEXT NOT NULL,
    property TEXT NOT NULL,
    start_date TEXT NOT NULL,
    end_date TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id,id)
);
CREATE INDEX seo_gsc_versions_site ON seo.gsc_versions(site_id,created_at DESC,id DESC);

CREATE TABLE seo.gsc_runs (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    binding_revision INTEGER NOT NULL,
    version_id TEXT,
    created_at TIMESTAMPTZ NOT NULL,
    finalized_at TIMESTAMPTZ,
    record JSONB NOT NULL,
    UNIQUE (site_id,id),
    FOREIGN KEY (site_id,id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,version_id) REFERENCES seo.gsc_versions(site_id,id)
);
CREATE INDEX seo_gsc_runs_site ON seo.gsc_runs(site_id,created_at DESC,id DESC);
CREATE INDEX seo_gsc_runs_final ON seo.gsc_runs(site_id,finalized_at DESC,id DESC) WHERE finalized_at IS NOT NULL;

CREATE TABLE seo.gsc_stage_rows (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    row_key TEXT NOT NULL,
    day TEXT NOT NULL,
    page TEXT NOT NULL,
    query TEXT NOT NULL,
    country TEXT NOT NULL,
    device TEXT NOT NULL,
    clicks BIGINT NOT NULL CHECK (clicks >= 0),
    impressions BIGINT NOT NULL CHECK (impressions > 0 AND clicks <= impressions),
    position DOUBLE PRECISION NOT NULL CHECK (position >= 1),
    PRIMARY KEY (task_id,row_key),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.gsc_runs(site_id,id)
);

CREATE TABLE seo.gsc_rows (
    site_id TEXT NOT NULL,
    version_id TEXT NOT NULL,
    row_key TEXT NOT NULL,
    day TEXT NOT NULL,
    page TEXT NOT NULL,
    query TEXT NOT NULL,
    country TEXT NOT NULL,
    device TEXT NOT NULL,
    clicks BIGINT NOT NULL CHECK (clicks >= 0),
    impressions BIGINT NOT NULL CHECK (impressions > 0 AND clicks <= impressions),
    position DOUBLE PRECISION NOT NULL CHECK (position >= 1),
    PRIMARY KEY (version_id,row_key),
    FOREIGN KEY (site_id,version_id) REFERENCES seo.gsc_versions(site_id,id)
);
CREATE INDEX seo_gsc_rows_window ON seo.gsc_rows (site_id,version_id,day);
