CREATE INDEX seo_gsc_versions_query ON seo.gsc_versions (site_id,query_key);
CREATE INDEX seo_gsc_runs_version_finalized ON seo.gsc_runs (site_id,version_id,finalized_at DESC,id DESC)
    WHERE finalized_at IS NOT NULL;
