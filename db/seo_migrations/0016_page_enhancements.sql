ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE seo.tasks ADD CONSTRAINT tasks_kind_check
    CHECK (kind IN ('analysis', 'page_sync', 'gsc_sync', 'market_sync', 'page_proposal', 'material_analysis', 'body_proposal', 'page_enhancement'));

CREATE TABLE seo.page_enhancements (
    site_id TEXT NOT NULL,
    id TEXT NOT NULL,
    snapshot_id TEXT NOT NULL,
    source_key TEXT NOT NULL,
    latest_revision INTEGER NOT NULL DEFAULT 0 CHECK (latest_revision >= 0),
    latest_task_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, id),
    FOREIGN KEY (site_id, snapshot_id) REFERENCES seo.link_snapshots(site_id, id),
    FOREIGN KEY (site_id, latest_task_id) REFERENCES seo.tasks(site_id, id)
);
CREATE INDEX seo_page_enhancements_list ON seo.page_enhancements(site_id, created_at DESC, id DESC);
CREATE INDEX seo_page_enhancements_sources ON seo.page_enhancements(site_id, source_key);

CREATE TABLE seo.page_enhancement_revisions (
    site_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    revision INTEGER NOT NULL CHECK (revision > 0),
    content_hash TEXT NOT NULL CHECK (length(content_hash) = 64),
    inputs_hash TEXT NOT NULL CHECK (length(inputs_hash) = 64),
    task_id TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, proposal_id, revision),
    UNIQUE (site_id, proposal_id, revision, content_hash, inputs_hash),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id) REFERENCES seo.page_enhancements(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.page_enhancement_qa (
    site_id TEXT NOT NULL,
    proposal_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    content_hash TEXT NOT NULL,
    inputs_hash TEXT NOT NULL,
    task_id TEXT NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, proposal_id, revision),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id, revision, content_hash, inputs_hash)
        REFERENCES seo.page_enhancement_revisions(site_id, proposal_id, revision, content_hash, inputs_hash),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);

CREATE TABLE seo.page_enhancement_requests (
    site_id TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL CHECK (length(request_hash) = 64),
    proposal_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    PRIMARY KEY (site_id, idempotency_key),
    UNIQUE (site_id, task_id),
    FOREIGN KEY (site_id, proposal_id) REFERENCES seo.page_enhancements(site_id, id),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id)
);
