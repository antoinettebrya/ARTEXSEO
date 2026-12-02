ALTER TABLE seo.task_stages
    DROP CONSTRAINT task_stages_check,
    DROP CONSTRAINT task_stages_depends_on_check,
    ADD CONSTRAINT seo_workflow_stage_role CHECK (
        (stage_type IN ('master','summary') AND role_key='seo_master')
        OR (stage_type='plan' AND role_key='seo_planner')
        OR (stage_type='specialist' AND role_key IN (
            'seo_researcher','seo_keyword_research','seo_technical','seo_content',
            'seo_on_page','seo_internal_link','seo_image','seo_wordpress'
        ))
    ),
    -- Up to eight specialist stages per revision, plus the current Planner.
    ADD CONSTRAINT seo_workflow_stage_dependency_limit CHECK (cardinality(depends_on) <= 25),
    ADD CONSTRAINT seo_workflow_specialist_contract CHECK (
        definition->'contract_version' IS NULL
        OR (stage_type='specialist' AND definition->'contract_version'='2'::jsonb)
    );

-- Enable the newly implemented managed workers on upgraded databases.
UPDATE public.agents SET enabled=true
WHERE agent_domain='seo' AND role='worker' AND builtin AND NOT interactive_shell AND NOT web_search
AND key IN ('seo_content','seo_on_page','seo_internal_link','seo_image','seo_wordpress');

UPDATE public.tools SET agents=agents || '["seo_content"]'::jsonb
WHERE key='seo_read_workflow_gsc' AND system AND kind='builtin' AND NOT (agents ? 'seo_content');
