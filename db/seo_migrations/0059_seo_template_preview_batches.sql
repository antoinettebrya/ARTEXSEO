-- A candidate can have several isolated preview batches before its aggregate
-- preview is published to the existing machine authorization ledger.
CREATE TABLE seo.template_preview_batches (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    batch_number INTEGER NOT NULL CHECK (batch_number BETWEEN 1 AND 9),
    stage_id UUID NOT NULL,
    graph_revision INTEGER NOT NULL CHECK (graph_revision > 0),
    record JSONB NOT NULL CHECK (jsonb_typeof(record)='object'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (site_id,task_id,revision,batch_number),
    FOREIGN KEY (site_id,task_id,revision) REFERENCES seo.template_candidates(site_id,task_id,revision),
    FOREIGN KEY (site_id,task_id,stage_id) REFERENCES seo.task_stages(site_id,seo_task_id,id)
);
CREATE TRIGGER seo_template_preview_batch_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_preview_batches
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

CREATE TABLE seo.template_preview_batch_frames (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    batch_number INTEGER NOT NULL,
    route TEXT NOT NULL,
    width INTEGER NOT NULL CHECK (width IN (412,1440)),
    sha256 TEXT NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    image BYTEA NOT NULL CHECK (octet_length(image) BETWEEN 1 AND 1048576),
    PRIMARY KEY (site_id,task_id,revision,batch_number,route,width),
    FOREIGN KEY (site_id,task_id,revision,batch_number) REFERENCES seo.template_preview_batches(site_id,task_id,revision,batch_number)
);
CREATE TRIGGER seo_template_preview_batch_frame_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_preview_batch_frames
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

-- Batch zero retains the existing aggregate verdict and historical row keys.
ALTER TABLE seo.template_visual_attempts
    ADD COLUMN batch_number INTEGER NOT NULL DEFAULT 0 CHECK (batch_number BETWEEN 0 AND 9),
    ADD COLUMN batch_sha256 TEXT,
    ADD CONSTRAINT seo_template_visual_batch_binding CHECK (
        (batch_number=0 AND batch_sha256 IS NULL) OR
        (batch_number>0 AND batch_sha256 IS NOT NULL AND batch_sha256 ~ '^[0-9a-f]{64}$'));
ALTER TABLE seo.template_visual_attempts
    DROP CONSTRAINT template_visual_attempts_site_id_task_id_candidate_sha256_key,
    ADD CONSTRAINT seo_template_visual_batch_unique UNIQUE (site_id,task_id,candidate_sha256,batch_number);
