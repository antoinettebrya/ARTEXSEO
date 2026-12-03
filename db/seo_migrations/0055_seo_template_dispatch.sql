CREATE TABLE seo.template_dispatches (
    site_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    transport TEXT NOT NULL CHECK (transport IN ('file','native')),
    action TEXT NOT NULL CHECK (action IN ('apply','restore')),
    state TEXT NOT NULL CHECK (state IN ('reserved','sending','not_sent','delivery_unknown','readback_pending',
        'rejected','not_executed','verified','restored','conflict','expired','authority_changed','exhausted','cancelled')),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    reason TEXT NOT NULL DEFAULT '',
    next_at TIMESTAMPTZ,
    recover_until TIMESTAMPTZ NOT NULL DEFAULT (clock_timestamp()+interval '2 hours'),
    PRIMARY KEY (site_id,operation_id,action),
    UNIQUE (site_id,task_id,action),
    FOREIGN KEY (site_id,task_id) REFERENCES seo.tasks(site_id,id)
);

CREATE TABLE seo.template_dispatch_events (
    sequence BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    site_id TEXT NOT NULL,
    operation_id UUID NOT NULL,
    action TEXT NOT NULL,
    state TEXT NOT NULL,
    attempt INTEGER NOT NULL,
    reason TEXT NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (site_id,operation_id,action) REFERENCES seo.template_dispatches(site_id,operation_id,action)
);
CREATE TRIGGER seo_template_dispatch_event_history BEFORE UPDATE OR DELETE OR TRUNCATE ON seo.template_dispatch_events
    FOR EACH STATEMENT EXECUTE FUNCTION seo.protect_approval_history();

-- An older committed packet has no send evidence. Its original operation can
-- only be reconciled. Closed tasks continue to use their original histories.
INSERT INTO seo.template_dispatches(site_id,task_id,operation_id,transport,action,state,reason)
SELECT r.site_id,r.task_id,r.operation_id,'native',r.action,'delivery_unknown','legacy_dispatch'
FROM seo.template_native_releases r JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
WHERE t.state IN ('queued','running');
INSERT INTO seo.template_dispatches(site_id,task_id,operation_id,transport,action,state,reason)
SELECT r.site_id,r.task_id,r.operation_id,'file','apply','delivery_unknown','legacy_dispatch'
FROM seo.template_file_releases r JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
WHERE t.state IN ('queued','running');
INSERT INTO seo.template_dispatches(site_id,task_id,operation_id,transport,action,state,reason)
SELECT r.site_id,r.task_id,r.operation_id,'file','restore','delivery_unknown','legacy_dispatch'
FROM seo.template_file_releases r JOIN seo.tasks t ON (t.site_id,t.id)=(r.site_id,r.task_id)
JOIN seo.template_file_release_events e ON (e.site_id,e.task_id,e.event)=(r.site_id,r.task_id,'restore')
WHERE t.state IN ('queued','running');
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM seo.template_dispatches;

ALTER TABLE seo.task_stages DROP CONSTRAINT task_stages_revision_check,
    ADD CONSTRAINT task_stages_revision_check CHECK (
        revision BETWEEN 1 AND CASE WHEN stage_type='template_publish' THEN 48
        WHEN stage_type IN ('release','monitor','image_gen','search_sync') THEN 5 ELSE 3 END
    );
