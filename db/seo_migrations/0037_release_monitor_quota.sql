ALTER TABLE seo.release_monitor_runs
    ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK (revision>=1),
    DROP CONSTRAINT release_monitor_runs_site_id_operation_id_hours_after_key,
    ADD UNIQUE (site_id,operation_id,hours_after,revision);

ALTER TABLE seo.release_monitor_replans
    ADD COLUMN observation_revision INTEGER NOT NULL DEFAULT 1 CHECK (observation_revision>=1),
    DROP CONSTRAINT release_monitor_replans_site_id_operation_id_hours_after_fkey;

ALTER TABLE seo.release_monitor_observations
    ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK (revision>=1),
    DROP CONSTRAINT release_monitor_observations_pkey,
    ADD PRIMARY KEY (site_id,operation_id,hours_after,revision);

ALTER TABLE seo.release_monitor_replans ADD CONSTRAINT release_monitor_replan_observation
    FOREIGN KEY (site_id,operation_id,hours_after,observation_revision)
    REFERENCES seo.release_monitor_observations(site_id,operation_id,hours_after,revision);

ALTER TABLE seo.release_monitor_admission_attempts
    ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK (revision>=1),
    DROP CONSTRAINT release_monitor_admission_attempts_pkey,
    ADD PRIMARY KEY (site_id,operation_id,hours_after,revision,replan,attempt);

-- Carry existing quota waits, including those that exhausted the old retry
-- limit, to their actual reset. Leave the original admission history intact.
INSERT INTO seo.release_monitor_admission_attempts
    (site_id,operation_id,hours_after,revision,replan,attempt,reason,next_attempt_at)
SELECT site_id,operation_id,hours_after,revision,replan,attempt+1,reason,
       date_trunc('day',recorded_at,'UTC')+INTERVAL '24 hours'
FROM (
    SELECT DISTINCT ON (site_id,operation_id,hours_after,revision,replan) *
    FROM seo.release_monitor_admission_attempts
    ORDER BY site_id,operation_id,hours_after,revision,replan,attempt DESC
) AS latest
WHERE reason='daily_quota';
