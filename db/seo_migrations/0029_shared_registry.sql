ALTER TABLE public.agents
    ADD COLUMN agent_domain TEXT NOT NULL DEFAULT 'legacy'
        CHECK (agent_domain IN ('legacy', 'seo'));

ALTER TABLE public.mcp_servers
    ADD COLUMN seo_site_id TEXT UNIQUE REFERENCES seo.sites(id),
    ADD COLUMN seo_revision BIGINT NOT NULL DEFAULT 0,
    ADD CONSTRAINT seo_mcp_transport CHECK (
        seo_site_id IS NULL OR
        (transport = 'http' AND NOT insecure AND command IS NULL AND seo_revision > 0)
    );
