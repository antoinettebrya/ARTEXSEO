ALTER TABLE public.tasks
    ADD COLUMN task_domain TEXT NOT NULL DEFAULT 'legacy'
    CHECK (task_domain IN ('legacy', 'seo'));
