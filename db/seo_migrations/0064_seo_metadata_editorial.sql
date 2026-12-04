ALTER TABLE seo.task_stages DROP CONSTRAINT seo_workflow_stage_contract,
    ADD CONSTRAINT seo_workflow_stage_contract CHECK (
        CASE WHEN stage_type IN ('write','review','repair','final_qa') THEN (
            definition->'contract_version' IN ('3'::jsonb,'5'::jsonb,'7'::jsonb,'31'::jsonb,'32'::jsonb,'33'::jsonb)
            AND definition->>'proposal_revision' IN ('1','2','3','4')
        ) IS TRUE
        WHEN stage_type IN ('template_implementation','template_code_review') THEN (
            definition->'contract_version'='8'::jsonb AND definition->>'proposal_revision' IN ('1','2','3')
        ) IS TRUE
        WHEN stage_type IN ('release','monitor','image_gen','search_sync','page_catalog','template_preview','template_visual_qa','template_publish') THEN definition->'contract_version' IS NOT DISTINCT FROM '4'::jsonb
            AND definition->>'proposal_revision' IS NULL
        WHEN stage_type IN ('topic_research','topic_qa') THEN definition->'contract_version' IS NOT DISTINCT FROM '6'::jsonb
            AND definition->>'proposal_revision' IS NULL
        ELSE definition->>'proposal_revision' IS NULL AND (
            definition->'contract_version' IS NULL
            OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
        ) END
    );
