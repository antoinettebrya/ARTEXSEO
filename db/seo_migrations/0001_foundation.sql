CREATE TABLE seo.agents (
    key TEXT PRIMARY KEY,
    config JSONB NOT NULL,
    CHECK (config->>'key' IS NOT NULL AND config->>'key' = key)
);

CREATE TABLE seo.tasks (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'completed', 'partial', 'failed')),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL
);

CREATE UNIQUE INDEX seo_tasks_one_active_site ON seo.tasks(site_id)
WHERE state IN ('queued', 'running');

CREATE INDEX seo_tasks_created ON seo.tasks(created_at DESC, id DESC);
