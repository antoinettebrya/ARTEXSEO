CREATE TABLE seo.platform_connections (
    kind TEXT NOT NULL CHECK (kind IN ('model', 'gsc', 'dataforseo')),
    id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    settings JSONB NOT NULL,
    secret BYTEA,
    verification JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (kind, id, revision),
    CHECK (kind = 'model' OR id = 'platform')
);
