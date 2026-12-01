CREATE TABLE seo.cms_connections (
    site_id text PRIMARY KEY REFERENCES seo.sites(id),
    id uuid NOT NULL UNIQUE,
    canonical_origin text NOT NULL CHECK (canonical_origin LIKE 'https://%'),
    remote_identity text NOT NULL CHECK (remote_identity <> ''),
    revision integer NOT NULL CHECK (revision > 0),
    status text NOT NULL CHECK (status IN ('verified','disabled')),
    credential bytea NOT NULL CHECK (octet_length(credential) >= 28),
    UNIQUE (site_id,id,remote_identity)
);

CREATE TABLE seo.cms_capabilities (
    site_id text NOT NULL,
    connection_id uuid NOT NULL,
    remote_identity text NOT NULL,
    revision integer NOT NULL CHECK (revision > 0),
    profile_hash text NOT NULL CHECK (profile_hash ~ '^[0-9a-f]{64}$'),
    verified_at timestamptz NOT NULL,
    profile jsonb NOT NULL CHECK (jsonb_typeof(profile) = 'object'),
    PRIMARY KEY (site_id,connection_id,revision),
    FOREIGN KEY (site_id,connection_id,remote_identity)
        REFERENCES seo.cms_connections(site_id,id,remote_identity)
);

ALTER TABLE seo.cms_connections ADD CONSTRAINT cms_current_profile
    FOREIGN KEY (site_id,id,revision) REFERENCES seo.cms_capabilities(site_id,connection_id,revision)
    DEFERRABLE INITIALLY DEFERRED;

CREATE TRIGGER cms_capabilities_keep BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.cms_capabilities
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE FUNCTION seo.guard_cms_connection() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.site_id,NEW.id,NEW.canonical_origin,NEW.remote_identity)
        IS DISTINCT FROM (OLD.site_id,OLD.id,OLD.canonical_origin,OLD.remote_identity)
        OR NOT ((NEW.revision=OLD.revision AND NEW.credential=OLD.credential AND NEW.status='disabled')
            OR (NEW.revision=OLD.revision+1 AND NEW.status='verified')) THEN
        RAISE EXCEPTION 'invalid CMS connection change';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER cms_connection_identity BEFORE UPDATE ON seo.cms_connections
    FOR EACH ROW EXECUTE FUNCTION seo.guard_cms_connection();

CREATE TRIGGER cms_connection_keep BEFORE DELETE OR TRUNCATE ON seo.cms_connections
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
