ALTER TABLE seo.tasks
    ADD COLUMN shared_task_id BIGINT UNIQUE REFERENCES public.tasks(id) ON DELETE RESTRICT,
    ADD COLUMN shared_intent_id BIGINT UNIQUE,
    ADD COLUMN idempotency_key TEXT,
    ADD COLUMN request_hash TEXT,
    ADD COLUMN model_snapshot JSONB,
    ADD COLUMN dispatched_profile_id BIGINT,
    ADD COLUMN dispatched_profile_revision BIGINT,
    ADD COLUMN dispatched_at TIMESTAMPTZ,
    ADD CONSTRAINT seo_shared_task_fields CHECK (
        (shared_task_id IS NULL AND shared_intent_id IS NULL AND idempotency_key IS NULL
         AND request_hash IS NULL AND model_snapshot IS NULL AND dispatched_at IS NULL)
        OR
        (shared_task_id IS NOT NULL AND shared_intent_id IS NOT NULL AND site_profile_version IS NOT NULL
         AND idempotency_key IS NOT NULL AND request_hash IS NOT NULL AND model_snapshot IS NOT NULL
         AND run_owner IS NULL AND lease_until IS NULL AND kind = 'analysis')
    ),
    ADD CONSTRAINT seo_shared_dispatch_fields CHECK (
        (dispatched_at IS NULL AND dispatched_profile_id IS NULL AND dispatched_profile_revision IS NULL)
        OR
        (dispatched_at IS NOT NULL AND dispatched_profile_id IS NOT NULL AND dispatched_profile_revision IS NOT NULL)
    );

CREATE UNIQUE INDEX seo_tasks_site_idempotency ON seo.tasks(site_id, idempotency_key)
WHERE shared_task_id IS NOT NULL;

CREATE FUNCTION seo.keep_shared_task_input() RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF ROW(NEW.id, NEW.site_id, NEW.site_profile_version, NEW.shared_task_id, NEW.shared_intent_id,
           NEW.idempotency_key, NEW.request_hash, NEW.model_snapshot, NEW.record->'goal', NEW.record->'scope')
       IS DISTINCT FROM
       ROW(OLD.id, OLD.site_id, OLD.site_profile_version, OLD.shared_task_id, OLD.shared_intent_id,
           OLD.idempotency_key, OLD.request_hash, OLD.model_snapshot, OLD.record->'goal', OLD.record->'scope')
    THEN
        RAISE EXCEPTION 'shared SEO task input is immutable';
    END IF;
    IF OLD.dispatched_at IS NOT NULL AND
       ROW(NEW.dispatched_at, NEW.dispatched_profile_id, NEW.dispatched_profile_revision)
       IS DISTINCT FROM ROW(OLD.dispatched_at, OLD.dispatched_profile_id, OLD.dispatched_profile_revision)
    THEN
        RAISE EXCEPTION 'shared SEO dispatch marker is immutable';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER keep_shared_seo_task_input
BEFORE UPDATE ON seo.tasks FOR EACH ROW WHEN (OLD.shared_task_id IS NOT NULL)
EXECUTE FUNCTION seo.keep_shared_task_input();

-- Keep the original SEO state vocabulary for historical readers. The native API
-- also exposes paused, timeout and cancellation through the shared task state.
CREATE FUNCTION seo.project_shared_task_state() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    projected TEXT;
BEGIN
    projected := CASE
        WHEN NEW.status = 'done' THEN 'completed'
        WHEN NEW.status IN ('failed', 'timeout') OR NEW.deleted_at IS NOT NULL THEN 'failed'
        WHEN NEW.queued THEN 'queued'
        ELSE 'running'
    END;
    UPDATE seo.tasks
    SET state = projected, revision = revision + 1, updated_at = now(),
        record = record || jsonb_build_object('state', projected, 'revision', revision + 1, 'updated_at', now())
    WHERE shared_task_id = NEW.id AND state IS DISTINCT FROM projected;
    RETURN NEW;
END;
$$;

CREATE TRIGGER project_shared_seo_task_state
AFTER UPDATE OF status, queued, deleted_at ON public.tasks
FOR EACH ROW WHEN (NEW.task_domain = 'seo')
EXECUTE FUNCTION seo.project_shared_task_state();
