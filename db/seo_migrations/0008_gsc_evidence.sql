ALTER TABLE seo.evidence ADD COLUMN gsc_version_id TEXT,
    ADD FOREIGN KEY (site_id,gsc_version_id) REFERENCES seo.gsc_versions(site_id,id);
CREATE INDEX seo_evidence_gsc_version ON seo.evidence(site_id,gsc_version_id)
    WHERE gsc_version_id IS NOT NULL;
