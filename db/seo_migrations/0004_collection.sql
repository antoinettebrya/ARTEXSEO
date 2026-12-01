ALTER TABLE seo.tasks ADD COLUMN kind TEXT NOT NULL DEFAULT 'analysis' CHECK (kind IN ('analysis', 'page_sync'));
ALTER TABLE seo.tasks ADD UNIQUE (site_id, id);

CREATE TABLE seo.pages (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    url_key TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    captured_at TIMESTAMPTZ NOT NULL,
    latest_version_id TEXT,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    UNIQUE (site_id, url_key)
);
CREATE INDEX seo_pages_list ON seo.pages(site_id, created_at DESC, id DESC);

CREATE TABLE seo.page_versions (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    page_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, page_id, id),
    FOREIGN KEY (site_id, page_id) REFERENCES seo.pages(site_id, id)
);
CREATE INDEX seo_versions_list ON seo.page_versions(site_id, page_id, created_at DESC, id DESC);
ALTER TABLE seo.pages ADD FOREIGN KEY (site_id, id, latest_version_id) REFERENCES seo.page_versions(site_id, page_id, id);

CREATE TABLE seo.page_observations (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    page_id TEXT NOT NULL,
    page_version_id TEXT,
    captured_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, task_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, page_id) REFERENCES seo.pages(site_id, id),
    FOREIGN KEY (site_id, page_id, page_version_id) REFERENCES seo.page_versions(site_id, page_id, id)
);
CREATE INDEX seo_observations_list ON seo.page_observations(site_id, page_id, captured_at DESC, id DESC);

CREATE TABLE seo.evidence (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    observation_id TEXT,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    UNIQUE (site_id, task_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, task_id, observation_id) REFERENCES seo.page_observations(site_id, task_id, id)
);

CREATE TABLE seo.tool_invocations (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);
CREATE INDEX seo_invocations_list ON seo.tool_invocations(site_id, started_at DESC, id DESC);
CREATE INDEX seo_invocations_task_list ON seo.tool_invocations(task_id, started_at DESC, id DESC);

CREATE TABLE seo.sync_runs (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    profile_version INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    FOREIGN KEY (site_id, id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, profile_version) REFERENCES seo.site_profile_versions(site_id, version)
);
CREATE INDEX seo_sync_list ON seo.sync_runs(site_id, created_at DESC, id DESC);
