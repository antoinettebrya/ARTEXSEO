CREATE TABLE seo.topic_admissions (
    site_id TEXT NOT NULL,
    id UUID NOT NULL,
    topic_id TEXT NOT NULL,
    topic_revision INTEGER NOT NULL,
    growth_revision INTEGER NOT NULL,
    task_id TEXT NOT NULL,
    path TEXT NOT NULL,
    quota_day DATE NOT NULL,
    timezone TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,topic_id),
    UNIQUE (site_id,path),
    UNIQUE (site_id,task_id),
    FOREIGN KEY (site_id,topic_id,topic_revision) REFERENCES seo.topic_versions(site_id,topic_id,revision),
    FOREIGN KEY (site_id,growth_revision) REFERENCES seo.topic_growth_versions(site_id,revision),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id)
);
CREATE INDEX seo_topic_admission_quota ON seo.topic_admissions(site_id,quota_day,timezone);
CREATE TRIGGER seo_topic_admission_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.topic_admissions
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.topic_admission_deferrals (
    site_id TEXT NOT NULL,
    topic_id TEXT NOT NULL,
    topic_revision INTEGER NOT NULL,
    reason TEXT NOT NULL,
    next_at TIMESTAMPTZ,
    checked_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,topic_id,topic_revision),
    FOREIGN KEY (site_id,topic_id,topic_revision) REFERENCES seo.topic_versions(site_id,topic_id,revision)
);

CREATE INDEX seo_search_archive_page_rotation
    ON seo.search_archive_versions(site_id,(requested#>>'{paths,0}'),captured_at DESC)
    WHERE source='pages';
