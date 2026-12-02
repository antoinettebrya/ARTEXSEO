-- Policy preference edits can share a release authority with their predecessor.
-- Earlier policies keep their own revision as their authority boundary.
ALTER TABLE seo.release_policy_versions
    ADD COLUMN authority_revision INTEGER,
    ADD CONSTRAINT seo_release_policy_authority_revision_check
        CHECK (authority_revision > 0 AND authority_revision < revision),
    ADD CONSTRAINT seo_release_policy_authority_revision_fk
        FOREIGN KEY (site_id,id,authority_revision) REFERENCES seo.release_policy_versions(site_id,id,revision);
