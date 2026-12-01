ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE seo.tasks ADD CONSTRAINT tasks_kind_check
    CHECK (kind IN ('analysis', 'page_sync', 'gsc_sync', 'market_sync', 'page_proposal', 'material_analysis', 'body_proposal'));

CREATE TABLE seo.body_proposals (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    material_set_id TEXT NOT NULL,
    report_id TEXT NOT NULL,
    report_version INTEGER NOT NULL,
    created_task_id TEXT NOT NULL,
    latest_task_id TEXT NOT NULL,
    mode TEXT NOT NULL CHECK (mode IN ('create', 'update')),
    page_id TEXT,
    base_version_id TEXT,
    latest_revision INTEGER NOT NULL DEFAULT 0 CHECK (latest_revision >= 0),
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    CHECK ((mode = 'create' AND page_id IS NULL AND base_version_id IS NULL) OR
           (mode = 'update' AND page_id IS NOT NULL AND base_version_id IS NOT NULL)),
    FOREIGN KEY (site_id, material_set_id) REFERENCES seo.material_sets(site_id, id),
    FOREIGN KEY (site_id, report_id, report_version) REFERENCES seo.report_versions(site_id, report_id, version),
    FOREIGN KEY (site_id, created_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, latest_task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, page_id, base_version_id) REFERENCES seo.page_versions(site_id, page_id, id)
);
CREATE INDEX seo_body_proposals_list ON seo.body_proposals(site_id, created_at DESC, id DESC);

CREATE TABLE seo.body_proposal_revisions (
    site_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    content_hash TEXT NOT NULL CHECK (length(content_hash) = 64),
    context_hash TEXT NOT NULL CHECK (length(context_hash) = 64),
    task_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, proposal_id, revision),
    UNIQUE (site_id, proposal_id, revision, content_hash, context_hash),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id) REFERENCES seo.body_proposals(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.body_proposal_qa (
    site_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    content_hash TEXT NOT NULL,
    context_hash TEXT NOT NULL,
    task_id TEXT NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, proposal_id, revision),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id, revision, content_hash, context_hash)
        REFERENCES seo.body_proposal_revisions(site_id, proposal_id, revision, content_hash, context_hash),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.body_proposal_requests (
    site_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL CHECK (length(request_hash) = 64),
    proposal_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    PRIMARY KEY (site_id, idempotency_key),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id) REFERENCES seo.body_proposals(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);
