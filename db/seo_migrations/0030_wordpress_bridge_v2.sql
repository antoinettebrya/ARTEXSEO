-- Preserve connection IDs, receipts, and references across installation replacement.
ALTER TABLE seo.cms_connections
    ADD COLUMN is_current boolean NOT NULL DEFAULT true,
    ADD COLUMN bridge_v2 boolean NOT NULL DEFAULT false,
    ADD COLUMN enrolled_at timestamptz;
CREATE OR REPLACE FUNCTION seo.guard_cms_connection() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.site_id,NEW.id,NEW.canonical_origin,NEW.remote_identity)
        IS DISTINCT FROM (OLD.site_id,OLD.id,OLD.canonical_origin,OLD.remote_identity)
        OR (OLD.enrolled_at IS NOT NULL AND NEW.enrolled_at IS DISTINCT FROM OLD.enrolled_at)
        OR (OLD.bridge_v2 AND NOT NEW.bridge_v2)
        OR (NOT OLD.is_current AND NEW IS DISTINCT FROM OLD)
        OR NOT (
          (NEW.revision=OLD.revision AND NEW.credential=OLD.credential
            AND NEW.bridge_v2=OLD.bridge_v2 AND NEW.status='disabled')
          OR (NEW.revision=OLD.revision+1 AND NEW.is_current AND NEW.status='verified')
          OR (OLD.enrolled_at IS NULL AND
              (to_jsonb(NEW)-'enrolled_at')=(to_jsonb(OLD)-'enrolled_at'))
        ) THEN
        RAISE EXCEPTION 'invalid CMS connection change';
    END IF;
    RETURN NEW;
END;
$$;

UPDATE seo.cms_connections c SET enrolled_at = (
    SELECT min(p.verified_at) FROM seo.cms_capabilities p WHERE (p.site_id,p.connection_id)=(c.site_id,c.id)
);
ALTER TABLE seo.cms_connections
    ALTER COLUMN enrolled_at SET NOT NULL,
    DROP CONSTRAINT cms_connections_pkey,
    ADD PRIMARY KEY (site_id,id),
    ADD CHECK (is_current OR status='disabled');
CREATE UNIQUE INDEX cms_connection_current_site ON seo.cms_connections(site_id) WHERE is_current;
CREATE UNIQUE INDEX cms_bridge_verified_installation ON seo.cms_connections(remote_identity) WHERE is_current AND bridge_v2;
