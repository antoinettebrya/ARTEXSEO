CREATE TABLE seo.issues (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    page_id TEXT NOT NULL,
    rule_key TEXT NOT NULL,
    subject TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('open','in_progress','pending_review','resolved','ignored')),
    revision INTEGER NOT NULL CHECK (revision > 0),
    first_seen_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    UNIQUE (site_id, page_id, rule_key, subject),
    FOREIGN KEY (site_id, page_id) REFERENCES seo.pages(site_id, id)
);
CREATE INDEX seo_issues_list ON seo.issues(site_id, first_seen_at DESC, id DESC);
CREATE INDEX seo_issues_state ON seo.issues(site_id, state, first_seen_at DESC, id DESC);

CREATE TABLE seo.issue_occurrences (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    issue_id TEXT NOT NULL,
    task_id TEXT,
    observed_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, task_id, id),
    UNIQUE (issue_id, task_id),
    FOREIGN KEY (site_id, issue_id) REFERENCES seo.issues(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);
CREATE INDEX seo_occurrences_list ON seo.issue_occurrences(site_id, issue_id, observed_at DESC, id DESC);

CREATE TABLE seo.occurrence_evidence (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    occurrence_id TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    PRIMARY KEY (occurrence_id, evidence_id),
    FOREIGN KEY (site_id, task_id, occurrence_id) REFERENCES seo.issue_occurrences(site_id, task_id, id),
    FOREIGN KEY (site_id, task_id, evidence_id) REFERENCES seo.evidence(site_id, task_id, id)
);

CREATE TABLE seo.reports (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    latest_version INTEGER NOT NULL CHECK (latest_version > 0),
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, id)
);
CREATE INDEX seo_reports_list ON seo.reports(site_id, created_at DESC, id DESC);

CREATE TABLE seo.report_versions (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    report_id TEXT NOT NULL,
    task_id TEXT NOT NULL UNIQUE,
    version INTEGER NOT NULL CHECK (version > 0),
    profile_version INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, report_id, version),
    UNIQUE (site_id, task_id, id),
    FOREIGN KEY (site_id, report_id) REFERENCES seo.reports(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, profile_version) REFERENCES seo.site_profile_versions(site_id, version)
);
CREATE INDEX seo_report_versions_list ON seo.report_versions(site_id, report_id, created_at DESC, id DESC);
ALTER TABLE seo.reports ADD FOREIGN KEY (site_id, id, latest_version)
    REFERENCES seo.report_versions(site_id, report_id, version) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE seo.report_evidence (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    version_id TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    PRIMARY KEY (version_id, evidence_id),
    FOREIGN KEY (site_id, task_id, version_id) REFERENCES seo.report_versions(site_id, task_id, id),
    FOREIGN KEY (site_id, task_id, evidence_id) REFERENCES seo.evidence(site_id, task_id, id)
);
