CREATE TABLE seo.sites (
    id TEXT PRIMARY KEY,
    origin TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('active', 'paused')),
    revision INTEGER NOT NULL CHECK (revision > 0),
    current_profile_version INTEGER NOT NULL CHECK (current_profile_version > 0)
);

CREATE TABLE seo.site_profile_versions (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    version INTEGER NOT NULL CHECK (version > 0),
    config_hash TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, version)
);

ALTER TABLE seo.sites ADD CONSTRAINT seo_site_profile_current
    FOREIGN KEY (id, current_profile_version) REFERENCES seo.site_profile_versions(site_id, version)
    DEFERRABLE INITIALLY DEFERRED;

-- Existing rows have unknown historical configuration. A NULL version keeps their original association.
ALTER TABLE seo.tasks ADD COLUMN site_profile_version INTEGER,
    ADD FOREIGN KEY (site_id, site_profile_version) REFERENCES seo.site_profile_versions(site_id, version);
