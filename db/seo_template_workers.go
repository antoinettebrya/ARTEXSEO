package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type SEOTemplateWorkerState struct {
	Scope               themeartifact.RemoteScope           `json:"scope"`
	State               string                              `json:"state"`
	ApplyAttempts       int                                 `json:"apply_attempts"`
	RestoreAttempts     int                                 `json:"restore_attempts"`
	CurrentVersion      string                              `json:"current_version,omitempty"`
	TargetVersion       string                              `json:"target_version"`
	Reason              string                              `json:"reason,omitempty"`
	Receipt             *themeartifact.Receipt              `json:"receipt,omitempty"`
	ObservedAt          *time.Time                          `json:"observed_at,omitempty"`
	IndependentConflict bool                                `json:"-"`
	ConflictCorrection  *themeartifact.OperationObservation `json:"-"`
}

func reserveSEOTemplateWorkers(tx *SEOBridgeTx, task lockedSEOWorkflow, operation string, workers []themeartifact.RemoteScope) error {
	if len(workers) == 0 {
		return nil
	}
	if len(workers) > 8 {
		return ErrSEOReleaseAuthority
	}
	c, err := tx.Connection("")
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(workers))
	for _, w := range workers {
		if !w.Valid() ||
			w.Installation != c.Remote || seen[w.Worker] {
			return ErrSEOReleaseAuthority
		}
		seen[w.Worker] = true
		if _, err := tx.q.ExecContext(tx.ctx, `WITH reserved AS (
INSERT INTO seo.template_deployment_workers(site_id,task_id,operation_id,worker_id,installation_id,state)
VALUES ($1,$2,$3,$4,$5,'reserved') RETURNING *)
INSERT INTO seo.template_deployment_worker_events(site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason)
SELECT site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason FROM reserved`,
			task.site, task.task, operation, w.Worker, w.Installation); err != nil {
			return err
		}
	}
	return nil
}

// A previous observation of a generation outside this operation is immutable
// evidence of independent change even if later observations return to the target.
const templateWorkerIndependentConflict = `EXISTS (SELECT 1 FROM seo.template_deployment_worker_events history
WHERE (history.site_id,history.operation_id,history.worker_id)=(n.site_id,n.operation_id,n.worker_id)
AND history.state='conflict' AND (history.reason='template_worker_atomic_conflict' OR (history.current_version<>''
AND history.current_version NOT IN (r.record#>>'{artifact,source_manifest_sha256}',r.record#>>'{artifact,target_manifest_sha256}'))))`

func loadSEOTemplateWorkers(ctx context.Context, q seoTemplateDirectoryQuery, site, task, operation string) ([]SEOTemplateWorkerState, error) {
	rows, err := q.QueryContext(ctx, `SELECT n.worker_id,n.installation_id,n.state,n.apply_attempts,n.restore_attempts,n.current_version,
  r.record#>>'{artifact,target_manifest_sha256}',n.reason,n.receipt,n.observed_at,n.state='conflict' AND `+templateWorkerIndependentConflict+`
FROM seo.template_deployment_workers n JOIN seo.template_file_releases r USING(site_id,task_id,operation_id)
WHERE n.site_id=$1 AND n.task_id=$2 AND ($3='' OR n.operation_id::text=$3)
ORDER BY n.worker_id`, site, task, operation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SEOTemplateWorkerState
	for rows.Next() {
		var state SEOTemplateWorkerState
		var raw []byte
		if err := rows.Scan(&state.Scope.Worker, &state.Scope.Installation, &state.State, &state.ApplyAttempts, &state.RestoreAttempts,
			&state.CurrentVersion, &state.TargetVersion, &state.Reason, &raw, &state.ObservedAt, &state.IndependentConflict); err != nil {
			return nil, err
		}
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &state.Receipt); err != nil {
				return nil, err
			}
		}
		out = append(out, state)
	}
	return out, rows.Err()
}

func (d *DB) SEOTemplateWorkers(ctx context.Context, shared, intent int64, token, op string) ([]SEOTemplateWorkerState, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	return loadSEOTemplateWorkers(ctx, tx.q, task.site, task.task, op)
}

// Dispatch to a worker requires its parent send fence and a fresh observation
// of the exact expected generation. Updates and events precede network writes.
func (d *DB) BeginSEOTemplateWorker(ctx context.Context, shared, intent int64, token, op, action string,
	scope themeartifact.RemoteScope) (bool, error) {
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
	if action != "apply" && action != "restore" {
		return false, ErrSEOReleaseAuthority
	}
	if err := checkSEOTemplateDispatchAuthority(tx, task, shared, run.ImpactDigest()); err != nil {
		return false, err
	}
	if _, err := tx.q.ExecContext(ctx, "SET LOCAL synchronous_commit = on"); err != nil {
		return false, err
	}
	res, err := tx.q.ExecContext(ctx, `WITH started AS (
UPDATE seo.template_deployment_workers n
SET state=CASE WHEN $5='apply' THEN 'applying' ELSE 'restoring' END,
    apply_attempts=n.apply_attempts+CASE WHEN $5='apply' THEN 1 ELSE 0 END,
    restore_attempts=n.restore_attempts+CASE WHEN $5='restore' THEN 1 ELSE 0 END,
    reason=''
FROM seo.template_dispatches dispatch JOIN seo.template_file_releases r USING(site_id,task_id,operation_id)
WHERE (n.site_id,n.task_id,n.operation_id,n.worker_id,n.installation_id)=($1,$2,$3,$4,$6)
AND (dispatch.site_id,dispatch.task_id,dispatch.operation_id)=(n.site_id,n.task_id,n.operation_id)
AND dispatch.action=$5 AND dispatch.state='sending' AND dispatch.recover_until>clock_timestamp()
AND n.observed_at>=clock_timestamp()-interval '1 minute'
AND (($5='apply' AND n.state='unapplied' AND n.current_version=r.record#>>'{artifact,source_manifest_sha256}'
      AND (r.record#>>'{artifact,expires_at}')::timestamptz>clock_timestamp()
      AND NOT EXISTS(SELECT 1 FROM seo.template_dispatches rollback
        WHERE (rollback.site_id,rollback.operation_id,rollback.action)=(n.site_id,n.operation_id,'restore')))
  OR ($5='restore' AND n.state IN ('applied','restoring') AND n.current_version=r.record#>>'{artifact,target_manifest_sha256}'))
RETURNING n.*)
INSERT INTO seo.template_deployment_worker_events(site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason,receipt)
SELECT site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason,receipt FROM started`,
		task.site, task.task, op, scope.Worker, action, scope.Installation)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	return true, tx.Commit()
}

func (d *DB) ObserveSEOTemplateWorker(ctx context.Context, shared, intent int64, token, op string, observed SEOTemplateWorkerState) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	var artifact SEOTemplateFileRelease
	var previous, previousVersion string
	var independentConflict bool
	var raw []byte
	err = tx.q.QueryRowContext(ctx, `SELECT r.record,n.state,n.current_version,n.state='conflict' AND `+templateWorkerIndependentConflict+`
FROM seo.template_file_releases r JOIN seo.template_deployment_workers n USING(site_id,task_id,operation_id)
WHERE (n.site_id,n.task_id,n.operation_id,n.worker_id,n.installation_id)=($1,$2,$3,$4,$5)
FOR UPDATE OF n`, task.site, task.task, op, observed.Scope.Worker, observed.Scope.Installation).Scan(&raw, &previous, &previousVersion, &independentConflict)
	if err != nil {
		return err
	}
	if json.Unmarshal(raw, &artifact) != nil || !validSEOTemplateWorkerObservation(previous, observed, artifact) {
		return ErrSEOReleaseAuthority
	}
	if previous == "conflict" && observed.State != previous &&
		(independentConflict || previousVersion != "" && previousVersion != artifact.Artifact.Source && previousVersion != artifact.Artifact.Target) {
		return ErrSEOReleaseAuthority
	}
	var evidence []byte
	if observed.Receipt != nil {
		evidence, err = json.Marshal(observed.Receipt)
		if err != nil {
			return err
		}
	}
	_, err = tx.q.ExecContext(ctx, `WITH readback AS (
UPDATE seo.template_deployment_workers SET state=$5,current_version=COALESCE(NULLIF($6,''),current_version),reason=$7,
 receipt=COALESCE($8::jsonb,receipt),observed_at=CASE WHEN $6='' THEN observed_at ELSE clock_timestamp() END
WHERE (site_id,task_id,operation_id,worker_id)=($1,$2,$3,$4) RETURNING *)
INSERT INTO seo.template_deployment_worker_events(site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason,receipt,observed_at)
SELECT site_id,operation_id,worker_id,state,apply_attempts,restore_attempts,current_version,reason,receipt,clock_timestamp() FROM readback`,
		task.site, task.task, op, observed.Scope.Worker, observed.State, observed.CurrentVersion, observed.Reason, evidence)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func validSEOTemplateWorkerObservation(previous string, observed SEOTemplateWorkerState, op SEOTemplateFileRelease) bool {
	a, r := op.Artifact, observed.Receipt
	current := observed.CurrentVersion
	if len(observed.Reason) > 160 || current != "" && !wordpress.ValidHash(current) ||
		r != nil && (r.Operation != a.ID || r.Source != a.Source || r.Target != a.Target || r.Payload != op.Payload) {
		return false
	}
	if previous == observed.State && current == "" && observed.Reason != "" && r == nil {
		return true
	}
	switch observed.State {
	case "applied":
		return previous != "restored" && current == a.Target && r != nil && r.State == "applied" &&
			(previous != "conflict" || validSEOTemplateWorkerConflictCorrection(observed, op))
	case "restored":
		return current == a.Source && r != nil && r.State == "restored" &&
			(previous != "conflict" || validSEOTemplateWorkerConflictCorrection(observed, op))
	case "unapplied", "expired", "rejected":
		return current == a.Source && (r == nil || r.State == "prepared") &&
			previous != "applied" && previous != "restored" && previous != "restoring" &&
			previous != "restore_unknown" && previous != "conflict"
	case "apply_unknown":
		return previous == "applying" || previous == "apply_unknown"
	case "restoring", "restore_unknown":
		return previous == "applied" || previous == "restoring" || previous == "restore_unknown" ||
			previous == "restore_rejected" && observed.State == "restoring" && r != nil && r.State == "restoring" && current == a.Target
	case "restore_rejected":
		return (previous == "restoring" || previous == "restore_rejected") &&
			current == a.Target && r != nil && r.State == "applied"
	case "conflict":
		return true
	default:
		return false
	}
}

func validSEOTemplateWorkerConflictCorrection(observed SEOTemplateWorkerState, op SEOTemplateFileRelease) bool {
	proof, a := observed.ConflictCorrection, op.Artifact
	if proof == nil || proof.Receipt == nil || observed.Receipt == nil || observed.Reason != "template_worker_conflict_corrected" {
		return false
	}
	worker := proof.Worker
	return proof.Contract == themeartifact.OperationObservationContract && proof.Operation == a.ID && proof.Payload == op.Payload &&
		*proof.Receipt == *observed.Receipt && worker.Contract == themeartifact.RemoteControlContract && worker.Scope == observed.Scope &&
		worker.Site == a.Site && worker.Theme == a.Theme && worker.Revision == a.PolicyRevision &&
		worker.CurrentVersion == observed.CurrentVersion && !worker.ObservedAt.IsZero()
}

func requireSEOTemplateWorkerPartial(tx *SEOBridgeTx, task lockedSEOWorkflow, operation string, receipt themeartifact.Receipt) error {
	var allowed bool
	err := tx.q.QueryRowContext(tx.ctx, `SELECT EXISTS(
SELECT 1 FROM seo.template_file_releases r
WHERE (r.site_id,r.task_id,r.operation_id)=($1,$2,$3)
AND r.record->>'payload_sha256'=$4
AND r.record#>>'{artifact,source_manifest_sha256}'=$5 AND r.record#>>'{artifact,target_manifest_sha256}'=$6
AND EXISTS (SELECT 1 FROM seo.template_deployment_workers n WHERE (n.site_id,n.operation_id)=(r.site_id,r.operation_id) AND n.state='applied')
AND EXISTS (SELECT 1 FROM seo.template_deployment_workers n WHERE (n.site_id,n.operation_id)=(r.site_id,r.operation_id)
 AND n.state IN ('conflict','rejected','expired'))
AND NOT EXISTS (SELECT 1 FROM seo.template_deployment_workers n WHERE (n.site_id,n.operation_id)=(r.site_id,r.operation_id)
 AND (n.state IN ('reserved','applying','apply_unknown','restore_unknown') OR n.observed_at IS NULL
 OR n.observed_at < clock_timestamp()-interval '1 minute'
 OR n.state='unapplied' AND n.apply_attempts>0)))`,
		task.site, task.task, operation, receipt.Payload, receipt.Source, receipt.Target).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrSEOReleaseAuthority
	}
	return nil
}

func requireSEOTemplateWorkerTerminal(tx *SEOBridgeTx, task lockedSEOWorkflow, operation, action string) error {
	var unverified bool
	err := tx.q.QueryRowContext(tx.ctx, `SELECT EXISTS(
SELECT 1 FROM seo.template_deployment_workers n JOIN seo.template_file_releases r USING(site_id,task_id,operation_id)
WHERE (n.site_id,n.task_id,n.operation_id)=($1,$2,$3)
AND NOT COALESCE(n.observed_at>=clock_timestamp()-interval '1 minute' AND CASE WHEN $4='apply'
  THEN n.state='applied' AND n.receipt->>'status'='applied' AND n.current_version=r.record#>>'{artifact,target_manifest_sha256}'
  ELSE (n.state='restored' AND n.receipt->>'status'='restored' OR n.state IN ('expired','rejected') OR n.state='unapplied' AND n.apply_attempts=0)
    AND n.current_version=r.record#>>'{artifact,source_manifest_sha256}' END,false))`,
		task.site, task.task, operation, action).Scan(&unverified)
	if err != nil {
		return err
	}
	if unverified {
		return ErrSEOReleaseAuthority
	}
	return nil
}

// SEOTemplateWorkerViews is used by the existing task inspector.
func (d *DB) SEOTemplateWorkerViews(ctx context.Context, site, task string) ([]SEOTemplateWorkerState, error) {
	return loadSEOTemplateWorkers(ctx, d, site, task, "")
}
