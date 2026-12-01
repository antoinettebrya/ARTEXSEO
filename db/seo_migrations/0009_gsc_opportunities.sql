CREATE TABLE seo.gsc_opportunity_policies (
    site_id TEXT PRIMARY KEY REFERENCES seo.sites(id),
    revision INTEGER NOT NULL CHECK (revision >= 2),
    record JSONB NOT NULL
);

CREATE TABLE seo.optimization_opportunities (
    site_id TEXT NOT NULL REFERENCES seo.sites(id),
    id TEXT NOT NULL,
    rule TEXT NOT NULL CHECK (rule IN ('low_ctr','visibility','decline')),
    state TEXT NOT NULL CHECK (state IN ('new','planned','addressed','dismissed')),
    revision INTEGER NOT NULL CHECK (revision > 0),
    first_seen_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id,id)
);
CREATE INDEX seo_opportunities_list ON seo.optimization_opportunities(site_id,first_seen_at DESC,id DESC);

CREATE TABLE seo.opportunity_observations (
    site_id TEXT NOT NULL,
    id TEXT NOT NULL,
    opportunity_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    version_id TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    record JSONB NOT NULL,
    PRIMARY KEY (site_id,id),
    UNIQUE (site_id,task_id,id),
    UNIQUE (site_id,opportunity_id,task_id),
    FOREIGN KEY (site_id,opportunity_id) REFERENCES seo.optimization_opportunities(site_id,id),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id),
    FOREIGN KEY (site_id,version_id) REFERENCES seo.gsc_versions(site_id,id)
);
CREATE INDEX seo_opportunity_history ON seo.opportunity_observations(site_id,opportunity_id,observed_at DESC,id DESC);

CREATE TABLE seo.opportunity_evidence (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    observation_id TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    PRIMARY KEY (site_id,observation_id,evidence_id),
    FOREIGN KEY (site_id,task_id,observation_id) REFERENCES seo.opportunity_observations(site_id,task_id,id),
    FOREIGN KEY (site_id,task_id,evidence_id) REFERENCES seo.evidence(site_id,task_id,id)
);
