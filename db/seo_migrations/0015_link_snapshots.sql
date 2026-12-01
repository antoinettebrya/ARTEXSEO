CREATE TABLE seo.link_snapshots (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    id TEXT NOT NULL CHECK (length(id) = 64),
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, id)
);
