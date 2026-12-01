ALTER TABLE seo.agents ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0);

ALTER TABLE seo.tasks
    ADD COLUMN run_owner TEXT,
    ADD COLUMN deadline_at TIMESTAMPTZ,
    ADD COLUMN lease_until TIMESTAMPTZ;

-- Work started by the previous binary has no owner. Retain its record and
-- let the new recovery loop expire it after the previous execution window.
UPDATE seo.tasks
SET deadline_at = created_at + INTERVAL '3 minutes',
    lease_until = created_at + INTERVAL '3 minutes 12 seconds'
WHERE state IN ('queued', 'running');

CREATE INDEX seo_tasks_expiring_lease ON seo.tasks (lease_until) WHERE state IN ('queued', 'running');
CREATE INDEX seo_tasks_site_created ON seo.tasks (site_id, created_at DESC, id DESC);
