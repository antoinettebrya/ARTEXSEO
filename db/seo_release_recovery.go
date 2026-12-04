package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

const SEOHostMaxAttempts = 5

type SEORecovery struct {
	Status    string     `json:"status"`
	Attempts  int        `json:"attempts"`
	NextAt    *time.Time `json:"next_attempt_at,omitempty"`
	LastError string     `json:"last_error,omitempty"`
}

const seoHostRecoverySelect = `SELECT CASE
 WHEN stage.state='waiting' AND retry.stage_id IS NOT NULL THEN jsonb_build_object(
    'status','retry_waiting','attempts',stage.revision-1,'next_attempt_at',retry.ready_at,'last_error',retry.reason)
 WHEN stage.state='running' AND retry.stage_id IS NOT NULL THEN jsonb_build_object(
    'status','recovering','attempts',stage.revision,'last_error',retry.reason)
 WHEN stage.output_snapshot->>'error' IN ('wordpress_recovery_exhausted','monitor_recovery_exhausted','wordpress_recovery_stopped')
 THEN jsonb_build_object('status',stage.output_snapshot->>'error','attempts',stage.revision,
    'last_error',COALESCE(NULLIF(stage.output_snapshot->'result'->>'reason',''),
       stage.output_snapshot->'result'->>'status',retry.reason))
 WHEN stage.state='cancelled' AND retry.stage_id IS NOT NULL
 THEN jsonb_build_object('status','cancelled','attempts',stage.revision-1,'last_error',retry.reason)
 ELSE NULL END AS record
FROM seo.task_stages stage LEFT JOIN seo.host_stage_retries retry ON retry.stage_id=stage.id`

func retrySEOHostStage(ctx context.Context, tx *sql.Tx, w lockedSEOWorkflow, old SEOWorkflowStage, out SEOWorkflowOutput, largeTemplate bool) error {
	if _, err := tx.ExecContext(ctx, `UPDATE seo.task_stages SET current_attempt=false WHERE id=$1`, old.ID); err != nil {
		return err
	}
	if err := insertSEOWorkflowStage(ctx, tx, w.site, w.task, w.shared, w.exploration, 0,
		old.Type, old.Generation, old.Revision+1, old.Definition, SEOModelSnapshot{}); err != nil {
		return err
	}
	delays := [...]int{5, 20, 60, 180, 300}
	delay := delays[min(old.Revision-1, len(delays)-1)]
	if out.Error == SEOTemplateBatchPending || old.Type == SEOTemplatePublishStage && out.Error == "template_restore_pending" {
		// Resume completed batches promptly and preserve the fresh restore permit.
		delay = delays[0]
	}
	if largeTemplate && out.Error == SEOTemplateBatchPending {
		// A completed batch hands off to a new fenced intent without a failure backoff.
		delay = 0
	}
	if old.Type == SEOTemplatePublishStage && out.Error == "template_restore_delivery_unknown" {
		delay = min(delay, delays[1])
	}
	var details struct{ Reason string }
	_ = json.Unmarshal(out.Result, &details)
	if details.Reason == "" {
		details.Reason = out.Error
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO seo.host_stage_retries(stage_id,ready_at,category,reason)
SELECT id,clock_timestamp()+$3*INTERVAL '1 second',$4,$5 FROM seo.task_stages
WHERE shared_task_id=$1 AND stage_key=$2 AND current_attempt`, w.shared, old.Key, delay, out.Error, details.Reason)
	if err != nil || old.Type != SEOTemplatePublishStage {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE seo.template_dispatches SET
next_at=clock_timestamp()+$3*INTERVAL '1 second' WHERE (site_id,task_id)=($1,$2)
AND state IN `+templateDispatchPending, w.site, w.task, delay)
	return err
}

// DueSEOHostRetries gives the shared Scheduler the original tasks to wake.
// ClaimSEOWorkflowIntent alone admits an attempt and enforces its ready time.
func (d *DB) DueSEOHostRetries(ctx context.Context) ([]int64, error) {
	rows, err := d.QueryContext(ctx, `SELECT stage.shared_task_id FROM seo.host_stage_retries retry
JOIN seo.task_stages stage ON stage.id=retry.stage_id
JOIN public.tasks task ON task.id=stage.shared_task_id
WHERE retry.ready_at<=clock_timestamp() AND stage.current_attempt AND stage.state='waiting'
  AND task.status='running' AND NOT task.paused AND NOT task.queued
  AND task.archived_at IS NULL AND task.deleted_at IS NULL
ORDER BY retry.ready_at,stage.shared_task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		tasks = append(tasks, id)
	}
	return tasks, rows.Err()
}

// MarkSEOReleaseSend commits independently before the POST while the caller
// holds the task claim and authority locks. Any crash after this commit leaves
// an ambiguous delivery until the original remote receipt can be read.
func (d *DB) MarkSEOReleaseSend(ctx context.Context, op *SEOReleaseExecution, claim string, since, until time.Time) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL synchronous_commit = on`); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO seo.release_send_evidence(site_id,operation_id,claim_hash,started_at,window_end)
SELECT site_id,operation_id,$3,$4,$5 FROM seo.release_execution_events
WHERE (site_id,operation_id,event)=($1,$2,'reserved') ON CONFLICT DO NOTHING`,
		op.Command.Grant.Site, op.Command.Grant.ID, wordpress.Hash([]byte(claim)), since, until)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// StableSEOPublicMismatch uses the former attempts of this exact release
// stage. Dispatch or connectivity retries cannot establish a stable mismatch.
func (x *SEOReleaseTx) StableSEOPublicMismatch(stage SEOClaimedWorkflowStage, current SEOReleaseSummary) (bool, error) {
	if stage.Revision < 3 || current.Task != x.run.TaskID || !eligibleSEOPublicMismatch(current) {
		return false, nil
	}
	rows, err := x.q.QueryContext(x.ctx, `SELECT output_snapshot FROM seo.task_stages
WHERE (site_id,seo_task_id,shared_task_id,stage_key,graph_revision,stage_type)=($1,$2,$3,$4,$5,$6)
AND revision IN ($7,$8) AND NOT current_attempt AND completed_at IS NOT NULL
ORDER BY revision DESC`, x.Site.ID, x.run.TaskID, stage.SharedTaskID, stage.Key, stage.Generation, SEOReleaseStage,
		stage.Revision-1, stage.Revision-2)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var previous []SEOWorkflowOutput
	for rows.Next() {
		var raw []byte
		var out SEOWorkflowOutput
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		if len(raw) == 0 {
			return false, nil
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return false, err
		}
		previous = append(previous, out)
	}
	return stableSEOPublicMismatch(current, previous), rows.Err()
}

func eligibleSEOPublicMismatch(record SEOReleaseSummary) bool {
	return record.Status == "readback_pending" && record.Reason == "public_seo_mismatch" &&
		record.Receipt != nil && record.Receipt.Action == wordpress.UpdateReleased && record.Receipt.Contract == wordpress.SEOPublishContract &&
		record.Receipt.ID == record.ID && record.Observed != nil && record.Observed.Hash == record.Receipt.After &&
		record.Observed.Version == record.Receipt.Version && record.Public != nil && record.Public.SEOHead != nil &&
		record.Public.Status == 200 && record.Public.BodyStatus == "matched" && !record.Public.ObservedAt.IsZero()
}

func stableSEOPublicMismatch(current SEOReleaseSummary, previous []SEOWorkflowOutput) bool {
	if len(previous) != 2 || !eligibleSEOPublicMismatch(current) {
		return false
	}
	last := current.Public.ObservedAt
	for _, output := range previous {
		var prior SEOReleaseSummary
		if output.Error != "wordpress_readback_pending" || !output.Retry ||
			json.Unmarshal(output.Result, &prior) != nil || !eligibleSEOPublicMismatch(prior) ||
			prior.ID != current.ID || prior.Task != current.Task || prior.Path != current.Path ||
			prior.Receipt.PayloadHash != current.Receipt.PayloadHash || prior.Receipt.Version != current.Receipt.Version ||
			prior.Observed.Hash != current.Observed.Hash || prior.Observed.Version != current.Observed.Version ||
			prior.Public.URL != current.Public.URL || *prior.Public.SEOHead != *current.Public.SEOHead ||
			!prior.Public.ObservedAt.Before(last) {
			return false
		}
		last = prior.Public.ObservedAt
	}
	return current.Public.ObservedAt.Sub(last) >= 20*time.Second
}

func (x *SEOReleaseTx) restoreHold(parent string) (bool, error) {
	var held bool
	err := x.q.QueryRowContext(x.ctx, `SELECT EXISTS (
SELECT 1 FROM seo.release_restore_holds h
WHERE (h.site_id,h.operation_id)=($1,$2) AND h.expires_at>clock_timestamp()
AND NOT EXISTS (SELECT 1 FROM seo.release_restore_settlements s
  WHERE (s.site_id,s.operation_id)=(h.site_id,h.operation_id)))`, x.Site.ID, parent).Scan(&held)
	return held, err
}

func settleSEOReleaseRecovery(ctx context.Context, tx *sql.Tx, shared int64, reason string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO seo.release_execution_events(site_id,operation_id,event,record)
SELECT op.site_id,op.id,'not_executed',jsonb_build_object('status','not_executed','reason',$2::text)
FROM seo.release_operations op JOIN seo.tasks t ON (t.site_id,t.id)=(op.site_id,op.task_id)
JOIN seo.release_execution_events r ON (r.site_id,r.operation_id,r.event)=(op.site_id,op.id,'reserved')
WHERE t.shared_task_id=$1 AND NOT EXISTS (
 SELECT 1 FROM seo.release_send_evidence sent WHERE (sent.site_id,sent.operation_id)=(op.site_id,op.id))
ON CONFLICT DO NOTHING`, shared, reason)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seo.release_restore_settlements(site_id,operation_id,outcome)
SELECT h.site_id,h.operation_id,CASE WHEN h.expires_at<=clock_timestamp() THEN 'expired' ELSE 'released' END
FROM seo.release_restore_holds h JOIN seo.release_operations op ON (op.site_id,op.id)=(h.site_id,h.operation_id)
JOIN seo.tasks t ON (t.site_id,t.id)=(op.site_id,op.task_id)
WHERE t.shared_task_id=$1 ON CONFLICT DO NOTHING`, shared)
	return err
}
