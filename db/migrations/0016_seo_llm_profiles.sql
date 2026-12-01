ALTER TABLE llm_profiles
    ADD COLUMN config_revision BIGINT NOT NULL DEFAULT 1 CHECK (config_revision > 0),
    ADD COLUMN seo_revoked_at TIMESTAMPTZ;

CREATE FUNCTION advance_llm_profile_config_revision() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.config_revision := OLD.config_revision;
    IF (to_jsonb(NEW) - 'seo_revoked_at') IS DISTINCT FROM
       (to_jsonb(OLD) - 'seo_revoked_at') THEN
        NEW.config_revision := OLD.config_revision + 1;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER llm_profile_config_revision
BEFORE UPDATE ON llm_profiles
FOR EACH ROW EXECUTE FUNCTION advance_llm_profile_config_revision();

-- Keep the accepted revision after a Profile is deleted. The live Profile row
-- still has to exist and be authorized before its frozen credentials are used.
CREATE TABLE llm_profile_versions (
    id BIGSERIAL PRIMARY KEY,
    profile_id BIGINT NOT NULL CHECK (profile_id > 0),
    config_revision BIGINT NOT NULL CHECK (config_revision > 0),
    sealed_profile TEXT NOT NULL CHECK (left(sealed_profile, 7) = 'enc:v1:'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (profile_id, config_revision)
);

CREATE SCHEMA IF NOT EXISTS seo;
CREATE TABLE seo.llm_role_bindings (
    role_key TEXT PRIMARY KEY CHECK (role_key ~ '^seo_[a-z][a-z0-9_]{0,59}$'),
    revision BIGINT NOT NULL CHECK (revision > 0),
    primary_profile_id BIGINT NOT NULL CHECK (primary_profile_id > 0),
    backup_profile_ids JSONB NOT NULL CHECK (jsonb_typeof(backup_profile_ids) = 'array'),
    legacy_role_revision BIGINT CHECK (legacy_role_revision > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
