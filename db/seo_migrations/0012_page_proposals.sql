ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE seo.tasks ADD CONSTRAINT tasks_kind_check
    CHECK (kind IN ('analysis', 'page_sync', 'gsc_sync', 'market_sync', 'page_proposal'));

CREATE TABLE seo.change_proposals (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    created_task_id TEXT NOT NULL,
    latest_task_id TEXT NOT NULL,
    source_task_id TEXT NOT NULL,
    report_id TEXT NOT NULL,
    report_version INTEGER NOT NULL,
    page_id TEXT NOT NULL,
    base_version_id TEXT NOT NULL,
    latest_revision INTEGER NOT NULL DEFAULT 0 CHECK (latest_revision >= 0),
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    FOREIGN KEY (site_id, created_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, latest_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, source_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, report_id, report_version) REFERENCES seo.report_versions(site_id, report_id, version),
    FOREIGN KEY (site_id, page_id, base_version_id) REFERENCES seo.page_versions(site_id, page_id, id)
);
CREATE INDEX seo_proposals_list ON seo.change_proposals(site_id, created_at DESC, id DESC);

CREATE TABLE seo.change_proposal_revisions (
    site_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    content_hash TEXT NOT NULL CHECK (length(content_hash) = 64),
    task_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, proposal_id, revision),
    UNIQUE (site_id, proposal_id, revision, content_hash),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id) REFERENCES seo.change_proposals(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.change_proposal_qa (
    site_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    content_hash TEXT NOT NULL,
    task_id TEXT NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, proposal_id, revision),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id, revision, content_hash)
        REFERENCES seo.change_proposal_revisions(site_id, proposal_id, revision, content_hash),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.change_proposal_requests (
    site_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    task_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    PRIMARY KEY (site_id, idempotency_key),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, proposal_id) REFERENCES seo.change_proposals(site_id, id)
);
