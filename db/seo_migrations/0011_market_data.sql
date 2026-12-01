ALTER TABLE seo.tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE seo.tasks ADD CONSTRAINT tasks_kind_check
    CHECK (kind IN ('analysis','page_sync','gsc_sync','market_sync'));

CREATE TABLE seo.market_configs (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    revision INTEGER NOT NULL CHECK (revision > 0),
    profile_revision INTEGER NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, revision),
    FOREIGN KEY (site_id, profile_revision) REFERENCES seo.site_profile_versions(site_id, version)
);

CREATE TABLE seo.market_connections (
    account_scope TEXT NOT NULL,
    connection_revision TEXT NOT NULL,
    status TEXT NOT NULL,
    checked_at TIMESTAMPTZ NOT NULL,
    catalogs JSONB NOT NULL,
    PRIMARY KEY (account_scope, connection_revision)
);

CREATE TABLE seo.market_runs (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    account_scope TEXT NOT NULL,
    connection_revision TEXT NOT NULL,
    config_revision INTEGER NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id, task_id),
    UNIQUE (site_id, idempotency_key),
    UNIQUE (site_id, task_id, account_scope, connection_revision),
    FOREIGN KEY (site_id, task_id) REFERENCES seo.tasks(site_id, id),
    FOREIGN KEY (site_id, config_revision) REFERENCES seo.market_configs(site_id, revision),
    FOREIGN KEY (account_scope, connection_revision) REFERENCES seo.market_connections(account_scope, connection_revision)
);

CREATE TABLE seo.market_attempts (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    account_scope TEXT NOT NULL,
    connection_revision TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('keyword_metrics','serp')),
    state TEXT NOT NULL CHECK (state IN ('prepared','dispatching','received','succeeded','failed','unknown')),
    fee_state TEXT NOT NULL CHECK (fee_state IN ('reserved','confirmed','unknown','released')),
    reserved_micro_usd BIGINT NOT NULL CHECK (reserved_micro_usd > 0),
    actual_micro_usd BIGINT CHECK (actual_micro_usd >= 0),
    budget_period TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    sent_at TIMESTAMPTZ,
    receipt_at TIMESTAMPTZ,
    request JSONB NOT NULL,
    response BYTEA CHECK (octet_length(response) <= 8388608),
    version_id TEXT,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    UNIQUE (site_id, task_id, kind, fingerprint),
    FOREIGN KEY (site_id, task_id, account_scope, connection_revision)
        REFERENCES seo.market_runs(site_id, task_id, account_scope, connection_revision),
    CHECK ((actual_micro_usd IS NOT NULL) = (fee_state = 'confirmed')),
    CHECK ((state = 'prepared') = (fee_state = 'reserved' AND sent_at IS NULL)),
    CHECK ((state = 'succeeded') = (version_id IS NOT NULL)),
    CHECK (state <> 'received' OR response IS NOT NULL)
);

CREATE UNIQUE INDEX seo_market_attempt_pending
    ON seo.market_attempts (site_id, account_scope, fingerprint)
    WHERE state IN ('prepared','dispatching','received','unknown');
CREATE INDEX seo_market_attempts_site ON seo.market_attempts (site_id, created_at DESC, id DESC);
CREATE INDEX seo_market_attempts_account ON seo.market_attempts (account_scope, sent_at);
CREATE INDEX seo_market_attempts_budget_period ON seo.market_attempts (account_scope, budget_period);
CREATE INDEX seo_market_attempts_task ON seo.market_attempts (task_id);
CREATE INDEX seo_market_attempts_active ON seo.market_attempts (task_id) WHERE state IN ('prepared','dispatching');

CREATE TABLE seo.market_versions (
    id TEXT PRIMARY KEY,
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    attempt_id TEXT NOT NULL,
    account_scope TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('keyword_metrics','serp')),
    observed_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    UNIQUE (site_id, id),
    UNIQUE (site_id, attempt_id),
    FOREIGN KEY (site_id, attempt_id) REFERENCES seo.market_attempts(site_id, id)
);
CREATE INDEX seo_market_versions_site ON seo.market_versions (site_id, kind, observed_at DESC, id DESC);
CREATE INDEX seo_market_versions_cache ON seo.market_versions (site_id, account_scope, fingerprint, observed_at DESC, id DESC);
ALTER TABLE seo.market_attempts ADD FOREIGN KEY (site_id, version_id) REFERENCES seo.market_versions(site_id, id);
