CREATE TABLE seo.accounts (
    id UUID PRIMARY KEY,
    login TEXT NOT NULL UNIQUE CHECK (login ~ '^[a-z0-9][a-z0-9._@+\-]{2,127}$'),
    password_hash TEXT NOT NULL CHECK (password_hash LIKE '$argon2id$v=19$%'),
    auth_version BIGINT NOT NULL DEFAULT 1 CHECK (auth_version > 0),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at TIMESTAMPTZ NOT NULL,
    last_login_at TIMESTAMPTZ,
    disabled_at TIMESTAMPTZ,
    CHECK ((status = 'disabled') = (disabled_at IS NOT NULL))
);

CREATE TABLE seo.site_memberships (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    account_id UUID NOT NULL REFERENCES seo.accounts(id),
    role TEXT NOT NULL CHECK (role IN ('site_owner', 'seo_requester', 'seo_approver', 'read_only')),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0),
    granted_by UUID,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    PRIMARY KEY (site_id, account_id),
    FOREIGN KEY (site_id, granted_by) REFERENCES seo.site_memberships(site_id, account_id)
);
CREATE INDEX seo_site_memberships_account ON seo.site_memberships(account_id, site_id) WHERE revoked_at IS NULL;

CREATE TABLE seo.account_sessions (
    token_hash TEXT PRIMARY KEY CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    account_id UUID NOT NULL REFERENCES seo.accounts(id),
    auth_version BIGINT NOT NULL CHECK (auth_version > 0),
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at > created_at),
    revoked_at TIMESTAMPTZ
);
CREATE INDEX seo_account_sessions_account ON seo.account_sessions(account_id) WHERE revoked_at IS NULL;
CREATE INDEX seo_account_sessions_expiration ON seo.account_sessions(expires_at);

CREATE TABLE seo.account_invitations (
    id UUID PRIMARY KEY,
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    login TEXT NOT NULL CHECK (login ~ '^[a-z0-9][a-z0-9._@+\-]{2,127}$'),
    role TEXT NOT NULL CHECK (role IN ('site_owner', 'seo_requester', 'seo_approver', 'read_only')),
    token_hash TEXT NOT NULL UNIQUE CHECK (token_hash ~ '^[0-9a-f]{64}$'),
    inviter_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at > created_at),
    accepted_at TIMESTAMPTZ,
    accepted_by UUID,
    revoked_at TIMESTAMPTZ,
    UNIQUE (site_id, id),
    FOREIGN KEY (site_id, inviter_id) REFERENCES seo.site_memberships(site_id, account_id),
    FOREIGN KEY (site_id, accepted_by) REFERENCES seo.site_memberships(site_id, account_id),
    CHECK ((accepted_at IS NULL) = (accepted_by IS NULL)),
    CHECK (accepted_at IS NULL OR revoked_at IS NULL)
);
CREATE INDEX seo_account_invitations_site ON seo.account_invitations(site_id, created_at DESC, id DESC);

CREATE TABLE seo.account_events (
    id UUID PRIMARY KEY,
    site_id TEXT REFERENCES seo.sites(id),
    actor_id UUID REFERENCES seo.accounts(id),
    subject_id UUID REFERENCES seo.accounts(id),
    invitation_id UUID,
    event_type TEXT NOT NULL CHECK (event_type IN ('owner_bootstrapped', 'invitation_created', 'invitation_revoked',
        'invitation_accepted', 'membership_revoked', 'password_changed', 'account_disabled')),
    created_at TIMESTAMPTZ NOT NULL,
    FOREIGN KEY (site_id, invitation_id) REFERENCES seo.account_invitations(site_id, id)
);
CREATE TRIGGER account_events_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.account_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.account_login_limits (
    scope_hash TEXT PRIMARY KEY CHECK (scope_hash ~ '^[0-9a-f]{64}$'),
    attempts INTEGER NOT NULL CHECK (attempts > 0),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX seo_account_login_limits_expiration ON seo.account_login_limits(expires_at);

-- Keep the versioned P2-03A record intact and release its active-work key.
DO $$
DECLARE legacy RECORD;
BEGIN
    FOR legacy IN SELECT id, site_id, version FROM seo.approvals WHERE status = 'pending'
        AND record->'requester'->>'kind' = 'workspace_credential' FOR UPDATE LOOP
        UPDATE seo.approvals SET status = 'stale', version = legacy.version + 1 WHERE id = legacy.id;
        INSERT INTO seo.approval_events(id, site_id, approval_id, version, event_type, status, actor_kind, actor_id, reason_code, created_at)
        VALUES(gen_random_uuid(), legacy.site_id, legacy.id, legacy.version + 1, 'stale', 'stale', 'system',
               'seo-approval-service', 'identity_upgrade_required', clock_timestamp());
    END LOOP;
END;
$$;
