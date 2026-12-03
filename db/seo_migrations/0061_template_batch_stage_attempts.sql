ALTER TABLE seo.task_stages DROP CONSTRAINT task_stages_revision_check,
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE
        WHEN stage_type='template_publish' THEN 48
        WHEN stage_type IN ('template_preview','template_visual_qa') THEN 12
        WHEN stage_type IN ('release','monitor','image_gen','search_sync') THEN 5
        ELSE 3 END
    );
