package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
)

type SEOTemplateReadbackProgress struct {
	Action    string                     `json:"action"`
	Completed int                        `json:"completed"`
	Total     int                        `json:"total"`
	Routes    []string                   `json:"next_routes,omitempty"`
	Recent    *SEONativeTemplateReadback `json:"recent,omitempty"`
	Recorded  bool                       `json:"-"`
	Candidate string                     `json:"-"`
	Impact    string                     `json:"-"`
}

var (
	ErrSEOTemplateReadbackExpired        = errors.New("template_readback_expired")
	ErrSEOTemplateReadbackReceiptChanged = errors.New("template_readback_receipt_changed")
)

func (p SEOTemplateReadbackProgress) Complete() bool {
	return p.Total > 0 && p.Completed == p.Total
}

type seoTemplateReadbackBinding struct {
	Routes            []string
	Candidate, Impact string
	Hash              string
	Expires           time.Time
}

// The signed release's candidate revision and frozen manifest provide identity
// for post-deployment work even if the current directory subsequently changes.
func readSEOTemplateReadbackBinding(x *SEOBridgeTx, task lockedSEOWorkflow, operation, action string) (seoTemplateReadbackBinding, error) {
	var binding seoTemplateReadbackBinding
	if !wordpress.ValidID(operation) || action != "apply" && action != "restore" {
		return binding, ErrSEOReleaseAuthority
	}
	run, err := readSEOTemplateImplementationRun(x.ctx, x.q, task.site, task.task)
	if err != nil {
		return binding, err
	}
	if run.Impact == nil || len(run.Policy.Routes) <= templateproof.BatchSize || !run.Impact.Valid() ||
		run.Impact.Coverage != "complete" || len(run.Impact.Routes) != len(run.Policy.Routes) {
		return binding, ErrSEOReleaseAuthority
	}
	for i, route := range run.Impact.Routes {
		if route.Path != run.Policy.Routes[i] {
			return binding, ErrSEOReleaseAuthority
		}
	}
	var candidate, scope string
	var elapsed bool
	err = x.q.QueryRowContext(x.ctx, `SELECT candidate.candidate_sha256,
 COALESCE(native.record#>>'{evidence,impact_manifest_sha256}',file.record#>>'{artifact,source_evidence_sha256}'),
 dispatch.recover_until,dispatch.recover_until<=clock_timestamp()
FROM seo.template_dispatches dispatch
LEFT JOIN seo.template_native_releases native USING(site_id,task_id,operation_id,action)
LEFT JOIN seo.template_file_releases file USING(site_id,task_id,operation_id)
JOIN seo.template_candidates candidate ON (candidate.site_id,candidate.task_id,candidate.revision)=
 (dispatch.site_id,dispatch.task_id,COALESCE(native.revision,file.revision))
WHERE (dispatch.site_id,dispatch.task_id,dispatch.operation_id,dispatch.action)=($1,$2,$3,$4)
AND dispatch.attempts>0
AND dispatch.state IN ('sending','delivery_unknown','readback_pending','verified','restored')`, task.site, task.task, operation, action).
		Scan(&candidate, &scope, &binding.Expires, &elapsed)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (scope != run.ImpactDigest() || !wordpress.ValidHash(candidate)) {
		return binding, ErrSEOReleaseAuthority
	}
	if err != nil {
		return binding, err
	}
	if elapsed {
		return binding, ErrSEOTemplateReadbackExpired
	}
	binding.Routes = run.Policy.Routes
	binding.Candidate, binding.Impact = candidate, scope
	binding.Hash = wordpress.Digest(struct {
		Candidate, Impact, Operation, Action string
		Generation                           int
	}{candidate, scope, operation, action, task.generation})
	return binding, nil
}

func readSEOTemplateReadbackProgress(x *SEOBridgeTx, task lockedSEOWorkflow, binding seoTemplateReadbackBinding,
	operation, action, receipt string, intent int64) (SEOTemplateReadbackProgress, error) {
	out := SEOTemplateReadbackProgress{Action: action, Candidate: binding.Candidate, Impact: binding.Impact,
		Total: (len(binding.Routes) + templateproof.BatchSize - 1) / templateproof.BatchSize}
	rows, err := x.q.QueryContext(x.ctx, `SELECT attempt.batch_number,to_json(attempt.routes),attempt.binding_sha256,
 attempt.receipt_sha256,attempt.result,attempt.reason,attempt.failed_route,attempt.observed_at,
 stage.shared_intent_id
FROM seo.template_readback_batches attempt JOIN seo.task_stages stage ON stage.id=attempt.stage_id
WHERE (attempt.site_id,attempt.task_id,attempt.operation_id,attempt.action)=($1,$2,$3,$4)
AND attempt.expires_at>clock_timestamp() ORDER BY attempt.sequence`, task.site, task.task, operation, action)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var recent SEONativeTemplateReadback
	var failedRoute string
	for rows.Next() {
		var batch int
		var observedIntent int64
		var rawPaths []byte
		var paths []string
		var hash, receiptHash, route string
		var row SEONativeTemplateReadback
		if err := rows.Scan(&batch, &rawPaths, &hash, &receiptHash, &row.Result, &row.Reason, &route, &row.ObservedAt, &observedIntent); err != nil {
			return out, err
		}
		if receipt == "" {
			receipt = receiptHash
		}
		if receiptHash != receipt {
			return out, ErrSEOTemplateReadbackReceiptChanged
		}
		if batch != out.Completed+1 || batch > out.Total || hash != binding.Hash ||
			json.Unmarshal(rawPaths, &paths) != nil || !slices.Equal(paths, seoTemplateReadbackRoutes(binding, batch)) {
			return out, ErrSEOReleaseAuthority
		}
		if row.Result == "verified" {
			out.Completed++
		}
		if row.Result == "mismatch" {
			row.MismatchCount, row.FirstMismatchAt = 1, &row.ObservedAt
			if recent.Result == "mismatch" && recent.Reason == row.Reason && failedRoute == route {
				row.MismatchCount = recent.MismatchCount + 1
				row.FirstMismatchAt = recent.FirstMismatchAt
			}
		}
		recent, failedRoute = row, route
		out.Recorded = observedIntent == intent
		out.Recent = &recent
	}
	if !out.Complete() {
		out.Routes = seoTemplateReadbackRoutes(binding, out.Completed+1)
	}
	return out, rows.Err()
}

func seoTemplateReadbackRoutes(binding seoTemplateReadbackBinding, number int) []string {
	start := (number - 1) * templateproof.BatchSize
	return binding.Routes[start:min(start+templateproof.BatchSize, len(binding.Routes))]
}

func (d *DB) SEOTemplateReadbackBatches(ctx context.Context, shared, intent int64, token, operation, action, receipt string) (SEOTemplateReadbackProgress, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return SEOTemplateReadbackProgress{}, err
	}
	defer tx.Close()
	if !wordpress.ValidHash(receipt) {
		return SEOTemplateReadbackProgress{}, ErrSEOReleaseAuthority
	}
	binding, err := readSEOTemplateReadbackBinding(tx, task, operation, action)
	if err != nil {
		return SEOTemplateReadbackProgress{}, err
	}
	out, err := readSEOTemplateReadbackProgress(tx, task, binding, operation, action, receipt, intent)
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (d *DB) RecordSEOTemplateReadbackBatch(ctx context.Context, shared, intent int64, token, operation, action, receipt string,
	routes []string, result, reason, failedRoute, evidence string) (SEOTemplateReadbackProgress, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return SEOTemplateReadbackProgress{}, err
	}
	defer tx.Close()
	if !wordpress.ValidHash(receipt) || !wordpress.ValidHash(evidence) || reason == "" || len(reason) > 160 {
		return SEOTemplateReadbackProgress{}, ErrSEOReleaseAuthority
	}
	binding, err := readSEOTemplateReadbackBinding(tx, task, operation, action)
	if err != nil {
		return SEOTemplateReadbackProgress{}, err
	}
	out, err := readSEOTemplateReadbackProgress(tx, task, binding, operation, action, receipt, intent)
	if err != nil {
		return out, err
	}
	if out.Recorded || out.Complete() {
		return out, tx.Commit()
	}
	if !slices.Equal(routes, out.Routes) || failedRoute != "" && !slices.Contains(routes, failedRoute) {
		return out, ErrSEOReleaseAuthority
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_readback_batches
(site_id,task_id,operation_id,action,stage_id,generation,batch_number,routes,binding_sha256,receipt_sha256,evidence_sha256,
 result,reason,failed_route,expires_at)
SELECT $1,$2,$3,$4,id,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14
FROM seo.task_stages WHERE shared_task_id=$15 AND shared_intent_id=$16 AND current_attempt`,
		task.site, task.task, operation, action, task.generation, out.Completed+1, routes, binding.Hash, receipt, evidence,
		result, reason, failedRoute, binding.Expires, shared, intent)
	if err != nil {
		return out, err
	}
	out, err = readSEOTemplateReadbackProgress(tx, task, binding, operation, action, receipt, intent)
	if err != nil {
		return out, err
	}
	if !out.Recorded {
		return out, ErrSEOTaskInactive
	}
	return out, tx.Commit()
}

func requireCompleteSEOTemplateReadback(tx *SEOBridgeTx, task lockedSEOWorkflow, operation, action string) error {
	var batched bool
	err := tx.q.QueryRowContext(tx.ctx, `SELECT COALESCE(jsonb_array_length(record#>'{impact,routes}'),0)>$3
FROM seo.template_implementation_runs WHERE (site_id,task_id)=($1,$2)`, task.site, task.task, templateproof.BatchSize).Scan(&batched)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !batched {
		return nil
	}
	if err != nil {
		return err
	}
	binding, err := readSEOTemplateReadbackBinding(tx, task, operation, action)
	if err != nil {
		return err
	}
	progress, err := readSEOTemplateReadbackProgress(tx, task, binding, operation, action, "", 0)
	if err != nil {
		return err
	}
	if !progress.Complete() {
		return ErrSEOReleaseAuthority
	}
	return nil
}
