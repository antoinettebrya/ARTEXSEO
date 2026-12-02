ALTER TABLE seo.task_stages
    DROP CONSTRAINT seo_workflow_stage_contract,
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->'proposal_revision' IS NULL
        ELSE definition->'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    );

CREATE TABLE seo.image_assets (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    proposal_revision INTEGER NOT NULL CHECK (proposal_revision BETWEEN 1 AND 4),
    plan_id TEXT NOT NULL CHECK (plan_id ~ '^[a-z][a-z0-9_-]{0,31}$'),
    attempt INTEGER NOT NULL CHECK (attempt BETWEEN 1 AND 3),
    id UUID NOT NULL,
    raw_sha256 TEXT NOT NULL CHECK (raw_sha256 ~ '^[0-9a-f]{64}$'),
    source_bytes INTEGER NOT NULL CHECK (source_bytes BETWEEN 1 AND 16777216),
    sha256 TEXT NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    format TEXT NOT NULL CHECK (format='webp'),
    width INTEGER NOT NULL CHECK (width BETWEEN 1 AND 4096),
    height INTEGER NOT NULL CHECK (height BETWEEN 1 AND 4096 AND width*height<=4194304),
    size_bytes INTEGER NOT NULL CHECK (size_bytes BETWEEN 1 AND 1048576),
    data BYTEA NOT NULL CHECK (octet_length(data)=size_bytes AND encode(sha256(data),'hex')=sha256),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,proposal_revision,plan_id,attempt),
    UNIQUE (site_id,id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.autonomous_content_runs(site_id,task_id)
);
CREATE TRIGGER image_asset_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.image_assets
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();
