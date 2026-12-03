package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

// Template dispatch has its own durable status, while execution continues to
// run through the original task, Scheduler and Intent lease.
type SEOTemplateDispatchState struct {
	State    string     `json:"state"`
	Attempts int        `json:"attempts"`
	NextAt   *time.Time `json:"next_at,omitempty"`
	Reason   string     `json:"reason,omitempty"`
}

type SEOTemplateDispatchView struct {
	Operation string `json:"operation_id"`
	Action    string `json:"action"`
	SEOTemplateDispatchState
}

func (d *DB) templateDispatchView(ctx context.Context, site, task string) ([]SEOTemplateDispatchView, error) {
	rows, err := d.QueryContext(ctx, `SELECT operation_id,action,state,attempts,next_at,reason FROM seo.template_dispatches
WHERE (site_id,task_id)=($1,$2) ORDER BY action`, site, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOTemplateDispatchView
	for rows.Next() {
		var dispatch SEOTemplateDispatchView
		if err := rows.Scan(&dispatch.Operation, &dispatch.Action, &dispatch.State, &dispatch.Attempts, &dispatch.NextAt, &dispatch.Reason); err != nil {
			return nil, err
		}
		out = append(out, dispatch)
	}
	return out, rows.Err()
}

const templateDispatchPending = `('reserved','sending','not_sent','delivery_unknown','readback_pending')`

func reserveSEOTemplateDispatch(x *SEOBridgeTx, task lockedSEOWorkflow, op, transport, action string) error {
	_, err := x.q.ExecContext(x.ctx, `WITH reserved AS (
INSERT INTO seo.template_dispatches(site_id,task_id,operation_id,transport,action,state)
VALUES($1,$2,$3,$4,$5,'reserved') ON CONFLICT DO NOTHING RETURNING *
)
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM reserved`, task.site, task.task, op, transport, action)
	return err
}

func (d *DB) SEOTemplateDispatch(ctx context.Context, shared, intent int64, token, op, action string) (SEOTemplateDispatchState, error) {
	var out SEOTemplateDispatchState
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return out, err
	}
	defer tx.Close()
	err = tx.q.QueryRowContext(ctx, `SELECT state,attempts,next_at,reason FROM seo.template_dispatches
WHERE (site_id,task_id,operation_id,action)=($1,$2,$3,$4)`, task.site, task.task, op, action).
		Scan(&out.State, &out.Attempts, &out.NextAt, &out.Reason)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// BeginSEOTemplateDispatch commits a send fence before remote I/O. A file
// worker's locked status may establish that a prepared pointer never moved.
// Native operations are eligible only when this ledger proves no send.
func (d *DB) BeginSEOTemplateDispatch(ctx context.Context, shared, intent int64, token, op, action string, confirmedNotExecuted bool) (bool, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return false, err
	}
	defer tx.Close()
	run, err := readSEOTemplateImplementationRun(ctx, tx.q, task.site, task.task)
	if err != nil {
		return false, err
	}
	if tx.Site.Status != "active" || !run.Policy.AutoPublish {
		return false, ErrSEOReleaseAuthority
	}
	if _, err := prepareSEOTemplateImplementation(ctx, tx.q, run.SEOTemplateImplementationRequest); err != nil {
		return false, err
	}
	impact := run.ImpactDigest()
	if impact != "" {
		adapter := themeartifact.ClassicDirectoryAdapter
		if run.UsesBatchedEvidence() {
			adapter = themeartifact.ClassicBatchedAdapter
		}
		var bound bool
		err := tx.q.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM seo.template_file_releases
WHERE (site_id,task_id,operation_id)=($1,$2,$3)
AND record#>>'{artifact,adapter_version}'=$6 AND record#>>'{artifact,source_evidence_sha256}'=$5
AND (NOT $7 OR $4='restore' OR (record#>>'{artifact,evidence,batch_evidence,valid_until_ms}')::bigint >
 (EXTRACT(EPOCH FROM clock_timestamp())*1000)::bigint)
UNION ALL
SELECT 1 FROM seo.template_native_releases
WHERE (site_id,task_id,operation_id,action)=($1,$2,$3,$4)
AND record#>>'{evidence,impact_manifest_sha256}'=$5
AND (NOT $7 OR $4='restore' OR (record#>>'{evidence,batch_evidence,valid_until_ms}')::bigint >
 (EXTRACT(EPOCH FROM clock_timestamp())*1000)::bigint))`, task.site, task.task, op, action, impact, adapter, run.UsesBatchedEvidence()).Scan(&bound)
		if err != nil {
			return false, err
		}
		if !bound {
			return false, ErrSEOReleaseAuthority
		}
	}
	if err := checkSEOTemplateDispatchAuthority(tx, task, shared, impact); err != nil {
		return false, err
	}
	if _, err := tx.q.ExecContext(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
		return false, err
	}
	res, err := tx.q.ExecContext(ctx, `WITH started AS (
UPDATE seo.template_dispatches SET state='sending',attempts=attempts+1,reason='',next_at=NULL
WHERE (site_id,task_id,operation_id,action)=($1,$2,$3,$4) AND recover_until>clock_timestamp()
AND (state IN ('reserved','not_sent') OR $5 AND transport='file' AND state IN ('sending','delivery_unknown','readback_pending'))
RETURNING *)
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM started`, task.site, task.task, op, action, confirmedNotExecuted)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	return true, tx.Commit()
}

func checkSEOTemplateDispatchAuthority(tx *SEOBridgeTx, task lockedSEOWorkflow, shared int64, impact string) error {
	var withinDeadline, profilesActive bool
	err := tx.q.QueryRowContext(tx.ctx, `SELECT COALESCE(task.deadline_at>clock_timestamp(),true),
EXISTS(SELECT 1 FROM seo.template_candidates c JOIN seo.template_code_reviews review USING(site_id,task_id,revision)
JOIN seo.template_visual_attempts vision ON (vision.site_id,vision.task_id,vision.candidate_sha256)=(c.site_id,c.task_id,c.candidate_sha256) AND vision.batch_number=0
JOIN seo.template_visual_results result ON (result.site_id,result.attempt_id)=(vision.site_id,vision.id)
WHERE (c.site_id,c.task_id)=($2,$3) AND review.verdict='passed' AND result.record->>'status'='passed'
AND COALESCE(c.record->>'impact_manifest_sha256','')=$4
AND COALESCE(result.record->>'impact_manifest_sha256','')=$4
AND c.revision=(SELECT max(revision) FROM seo.template_candidates WHERE (site_id,task_id)=($2,$3))
AND 3=(SELECT count(*) FROM public.llm_profiles p WHERE p.seo_revoked_at IS NULL AND p.id IN (
 NULLIF(c.record#>>'{writer_profile,profile_id}','')::bigint,
 NULLIF(review.record#>>'{reviewer_profile,profile_id}','')::bigint,
 NULLIF(vision.profile->>'profile_id','')::bigint)))
FROM public.tasks task WHERE task.id=$1`, shared, task.site, task.task, impact).Scan(&withinDeadline, &profilesActive)
	if err != nil {
		return err
	}
	if !withinDeadline || !profilesActive {
		return ErrSEOReleaseAuthority
	}
	return nil
}

func (d *DB) RecordSEOTemplateDispatch(ctx context.Context, shared, intent int64, token, op, action, state, reason string) error {
	return d.recordSEOTemplateDispatch(ctx, shared, intent, token, op, action, state, reason, nil)
}

func (d *DB) recordSEOTemplateDispatch(ctx context.Context, shared, intent int64, token, op, action, state, reason string, fileReport []byte) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	if state == "verified" {
		if err := requireSEOTemplateWorkerTerminal(tx, task, op, action); err != nil {
			return err
		}
		if err := requireCompleteSEOTemplateReadback(tx, task, op, action); err != nil {
			return err
		}
	}
	updated, err := tx.q.ExecContext(ctx, `WITH observed AS (
UPDATE seo.template_dispatches SET state=$5,reason=$6,next_at=NULL
WHERE (site_id,task_id,operation_id,action)=($1,$2,$3,$4) AND state IN `+templateDispatchPending+`
AND (state,reason) IS DISTINCT FROM ($5,$6) RETURNING *)
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM observed`, task.site, task.task, op, action, state, reason)
	if err != nil {
		return err
	}
	if len(fileReport) > 0 {
		count, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrSEOReleaseAuthority
		}
		if _, err := tx.q.ExecContext(ctx, `INSERT INTO seo.template_file_release_events(site_id,task_id,event,record)
VALUES($1,$2,'verified',$3) ON CONFLICT DO NOTHING`, task.site, task.task, fileReport); err != nil {
			return err
		}
	}
	if state == "conflict" || state == "verified" {
		if err := scheduleSEOTemplateImpactRecapture(tx, task, state == "conflict"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scheduleSEOTemplateImpactRecapture(tx *SEOBridgeTx, task lockedSEOWorkflow, includeFixed bool) error {
	// A verified directory write can alter the observed dependencies of another
	// object. Make the affected route proofs due before admitting another task.
	_, err := tx.q.ExecContext(tx.ctx, `UPDATE seo.template_route_states route SET next_at=LEAST(route.next_at,clock_timestamp())
FROM seo.template_implementation_runs run WHERE (run.site_id,run.task_id)=($1,$2)
AND ($3 OR run.record ? 'impact') AND route.site_id=run.site_id
AND route.latest_version::text=run.record->'evidence_versions'->>route.route`, task.site, task.task, includeFixed)
	return err
}

func templateRecoveryPending(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow) (bool, error) {
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.template_dispatches
WHERE (site_id,task_id)=($1,$2) AND state IN `+templateDispatchPending+` AND recover_until>clock_timestamp())`,
		w.site, w.task).Scan(&pending)
	return pending, err
}

// settleSEOTemplateRestore runs in the same leased transaction as the
// verified restore evidence. Either both dispatches reach restored or neither does.
func settleSEOTemplateRestore(tx *SEOBridgeTx, task lockedSEOWorkflow, transport, parent, restore string) error {
	var eligible, settled int
	err := tx.q.QueryRowContext(tx.ctx, `SELECT count(*),count(*) FILTER (WHERE state='restored') FROM seo.template_dispatches
WHERE (site_id,task_id,transport)=($1,$2,$3)
AND (action,operation_id) IN (('apply',$4::uuid),('restore',$5::uuid))
AND (state='restored' OR state IN `+templateDispatchPending+`)`, task.site, task.task, transport, parent, restore).Scan(&eligible, &settled)
	if err != nil {
		return err
	}
	if eligible != 2 {
		return ErrSEOReleaseAuthority
	}
	if settled == 2 {
		return nil
	}
	if err := requireSEOTemplateWorkerTerminal(tx, task, parent, "restore"); err != nil {
		return err
	}
	if err := requireCompleteSEOTemplateReadback(tx, task, restore, "restore"); err != nil {
		return err
	}
	_, err = tx.q.ExecContext(tx.ctx, `WITH settled AS (
UPDATE seo.template_dispatches SET state='restored',reason='template_release_restored',next_at=NULL
WHERE (site_id,task_id,transport)=($1,$2,$3)
AND (action,operation_id) IN (('apply',$4::uuid),('restore',$5::uuid))
AND state IN `+templateDispatchPending+` RETURNING *)
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM settled`, task.site, task.task, transport, parent, restore)
	if err != nil {
		return err
	}
	return scheduleSEOTemplateImpactRecapture(tx, task, false)
}

func stopSEOTemplateDispatches(ctx context.Context, tx *sql.Tx, shared int64, reason string) error {
	_, err := tx.ExecContext(ctx, `WITH closed AS (
UPDATE seo.template_dispatches dispatch SET state=CASE
 WHEN dispatch.state IN ('reserved','not_sent') THEN 'not_executed'
 WHEN $2='cancelled' THEN 'cancelled' ELSE 'exhausted' END,
 reason=$2,next_at=NULL FROM seo.tasks task WHERE task.shared_task_id=$1
 AND (dispatch.site_id,dispatch.task_id)=(task.site_id,task.id) AND dispatch.state IN `+templateDispatchPending+` RETURNING dispatch.*)
INSERT INTO seo.template_dispatch_events(site_id,operation_id,action,state,attempt,reason)
SELECT site_id,operation_id,action,state,attempts,reason FROM closed`, shared, reason)
	return err
}
