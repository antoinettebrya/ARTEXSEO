-- Keep old rows intact while accommodating the 43 bounded batches of a
-- complete 512-route plan. Application authorization still enforces each
-- site's frozen limit and the exact signed coverage.
ALTER TABLE seo.template_preview_batches
    DROP CONSTRAINT template_preview_batches_batch_number_check,
    ADD CONSTRAINT template_preview_batches_batch_number_check CHECK (batch_number BETWEEN 1 AND 43);

ALTER TABLE seo.template_visual_attempts
    DROP CONSTRAINT template_visual_attempts_batch_number_check,
    ADD CONSTRAINT template_visual_attempts_batch_number_check CHECK (batch_number BETWEEN 0 AND 43);

ALTER TABLE seo.template_readback_batches
    DROP CONSTRAINT template_readback_batches_batch_number_check,
    ADD CONSTRAINT template_readback_batches_batch_number_check CHECK (batch_number BETWEEN 1 AND 43);

ALTER TABLE seo.task_stages DROP CONSTRAINT task_stages_revision_check,
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE
        WHEN stage_type='template_publish' THEN 160
        WHEN stage_type IN ('template_preview','template_visual_qa') THEN 52
        WHEN stage_type IN ('release','monitor','image_gen','search_sync') THEN 5
        ELSE 3 END
    );
