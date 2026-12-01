CREATE UNIQUE INDEX seo_approval_decisions_receipt_key ON seo.approval_decisions(site_id, approval_id, version, id, actor_id);

CREATE TABLE seo.approval_decision_receipts (
    site_id TEXT NOT NULL,
    approval_id UUID NOT NULL,
    approval_version INTEGER NOT NULL CHECK (approval_version > 1),
    decision_id UUID NOT NULL,
    actor_id UUID NOT NULL,
    actor_ref TEXT GENERATED ALWAYS AS (actor_id::text) STORED,
    membership_role TEXT NOT NULL CHECK (membership_role IN ('site_owner', 'seo_approver')),
    membership_revision INTEGER NOT NULL CHECK (membership_revision > 0),
    permission_policy TEXT NOT NULL,
    idempotency_key TEXT NOT NULL CHECK (idempotency_key ~ '^[a-zA-Z0-9_-]{8,128}$'),
    request_hash TEXT NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    review_note TEXT NOT NULL CHECK (char_length(review_note) <= 500),
    PRIMARY KEY (site_id, idempotency_key),
    UNIQUE (site_id, approval_id, approval_version),
    FOREIGN KEY (site_id, approval_id, approval_version, decision_id, actor_ref)
        REFERENCES seo.approval_decisions(site_id, approval_id, version, id, actor_id),
    FOREIGN KEY (site_id, actor_id) REFERENCES seo.site_memberships(site_id, account_id)
);

CREATE TRIGGER approval_decision_receipts_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.approval_decision_receipts
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
