CREATE TABLE seo.gsc_connections (
    site_id TEXT PRIMARY KEY REFERENCES seo.sites(id),
    revision INTEGER NOT NULL CHECK (revision > 0),
    property TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('authorized','connected','reauthorize','property_denied','disconnected')),
    credential BYTEA,
    checked_at TIMESTAMPTZ,
    CHECK ((status = 'disconnected') = (credential IS NULL))
);
