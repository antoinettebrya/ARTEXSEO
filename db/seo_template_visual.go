package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/google/uuid"
)

const SEOTemplateVisualStage = "template_visual_qa"

var ErrSEOTemplateVisualBudget = errors.New("template_visual_budget_exceeded")

type SEOTemplateVisualWork struct {
	AttemptID string
	Frames    []SEOTemplateRenderCapture
	Result    *SEOTemplateVisualResult
	Batch     int
	Total     int
	BatchHash string
	Budget    int
}

type SEOTemplateVisualResult struct {
	Status         string `json:"status"`
	Candidate      string `json:"candidate_sha256"`
	Reason         string `json:"reason"`
	RequestID      string `json:"request_id,omitempty"`
	InputTokens    int    `json:"input_tokens"`
	OutputTokens   int    `json:"output_tokens"`
	ImpactManifest string `json:"impact_manifest_sha256,omitempty"`
	Batch          int    `json:"batch_number,omitempty"`
	BatchHash      string `json:"batch_sha256,omitempty"`
}

func (d *DB) BeginSEOTemplateVisual(ctx context.Context, shared, intent int64, token string,
	model SEOModelCandidate, candidate, impact string) (SEOTemplateVisualWork, error) {
	var work SEOTemplateVisualWork
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplateVisualStage)
	if err != nil {
		return work, err
	}
	defer tx.Close()
	run, err := readSEOTemplateImplementationRun(ctx, tx.q, task.site, task.task)
	if err != nil {
		return work, err
	}
	if run.ImpactDigest() != impact {
		return work, ErrSEOReleaseAuthority
	}
	var raw []byte
	err = tx.q.QueryRowContext(ctx, `SELECT result.record FROM seo.template_visual_attempts a
LEFT JOIN seo.template_visual_results result ON (result.site_id,result.attempt_id)=(a.site_id,a.id)
WHERE (a.site_id,a.task_id,a.candidate_sha256)=($1,$2,$3) AND a.batch_number=0`, task.site, task.task, candidate).Scan(&raw)
	if err == nil {
		if len(raw) == 0 {
			work.Result = &SEOTemplateVisualResult{Status: "unknown", Candidate: candidate, Reason: "template_visual_delivery_unknown", ImpactManifest: impact}
		} else if json.Unmarshal(raw, &work.Result) != nil || work.Result == nil || work.Result.ImpactManifest != impact {
			return work, ErrSEOTaskInput
		}
		return work, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return work, err
	}
	if _, err := prepareSEOTemplateImplementation(ctx, tx.q, run.SEOTemplateImplementationRequest); err != nil {
		return work, err
	}
	if err := lockSEOWorkflowRole(ctx, tx.q, SEOVisualQARole); err != nil {
		return work, err
	}
	var current int64
	err = tx.q.QueryRowContext(ctx, `SELECT profile.id FROM public.llm_profiles profile
JOIN public.llm_profile_versions version ON version.profile_id=profile.id AND version.config_revision=$2
WHERE profile.id=$1 AND profile.seo_revoked_at IS NULL AND EXISTS(
 SELECT 1 FROM seo.tasks t,jsonb_array_elements(t.workflow_models->'seo_visual_qa'->'candidates') c
 WHERE (t.site_id,t.id)=($3,$4) AND c->>'profile_id'=$1::bigint::text AND c->>'profile_revision'=$2::integer::text
 AND c->>'vision_input'='true') FOR SHARE OF profile`, model.ProfileID, model.ProfileRevision, task.site, task.task).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return work, ErrSEOModelUnavailable
	}
	if err != nil {
		return work, err
	}
	routes := run.Policy.Routes
	if run.UsesBatchedEvidence() {
		batch, prior, err := nextSEOTemplateVisualBatch(tx, run, task, candidate, model.SEOProfileRef)
		if err != nil {
			return work, err
		}
		if prior != nil {
			work.Result = prior
			return work, tx.Commit()
		}
		work.Batch, work.Total, work.BatchHash = batch.Number, len(run.RouteBatches()), batch.digest()
		work.Budget, err = remainingSEOTemplateVisualBudget(tx, task)
		if err != nil {
			return work, err
		}
		if work.Budget < 1 {
			return work, ErrSEOTemplateVisualBudget
		}
		routes = batch.Routes
	}
	frameQuery := `SELECT f.route,f.width,f.image,f.sha256
FROM seo.template_preview_frames f JOIN seo.template_preview_results v USING(site_id,task_id,revision)
WHERE (v.site_id,v.task_id)=($1,$2) AND v.record->>'candidate_sha256'=$3
AND COALESCE(v.record->>'impact_manifest_sha256','')=$4 AND f.route=ANY($5::text[]) ORDER BY f.route,f.width DESC`
	args := []any{task.site, task.task, candidate, impact, routes}
	if run.BatchContract == templateproof.LargeContract {
		frameQuery = `SELECT f.route,f.width,f.image,f.sha256
FROM seo.template_preview_batch_frames f JOIN seo.template_preview_batches b USING(site_id,task_id,revision,batch_number)
WHERE (b.site_id,b.task_id,b.batch_number,b.graph_revision)=($1,$2,$6,$7)
AND b.record#>>'{proof,candidate_sha256}'=$3 AND b.record#>>'{proof,impact_manifest_sha256}'=$4
AND f.route=ANY($5::text[]) ORDER BY f.route,f.width DESC`
		args = append(args, work.Batch, task.generation)
	}
	rows, err := tx.q.QueryContext(ctx, frameQuery, args...)
	if err != nil {
		return work, err
	}
	for rows.Next() {
		var frame SEOTemplateRenderCapture
		var hash string
		if err := rows.Scan(&frame.Route, &frame.Width, &frame.Screenshot, &hash); err != nil {
			rows.Close()
			return work, err
		}
		if !slices.Contains(routes, frame.Route) || len(work.Frames) >= templateproof.BatchSize*2 || wordpress.Hash(frame.Screenshot) != hash {
			rows.Close()
			return work, ErrSEOTaskInput
		}
		work.Frames = append(work.Frames, frame)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(work.Frames) != 2*len(routes) {
		if err == nil {
			err = ErrSEOTaskInput
		}
		return work, err
	}
	work.AttemptID = uuid.NewString()
	raw, err = json.Marshal(model.SEOProfileRef)
	if err != nil {
		return work, err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_visual_attempts(site_id,id,task_id,candidate_sha256,profile,batch_number,batch_sha256)
VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''))`, task.site, work.AttemptID, task.task, candidate, raw, work.Batch, work.BatchHash)
	if err != nil {
		return work, err
	}
	return work, tx.Commit()
}

func (d *DB) FinishSEOTemplateVisual(ctx context.Context, shared, intent int64, token, attempt string, result SEOTemplateVisualResult) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplateVisualStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	run, err := readSEOTemplateImplementationRun(ctx, tx.q, task.site, task.task)
	if err != nil {
		return err
	}
	if run.ImpactDigest() != result.ImpactManifest || run.UsesBatchedEvidence() != (result.Batch > 0) {
		return ErrSEOReleaseAuthority
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	updated, err := tx.q.ExecContext(ctx, `INSERT INTO seo.template_visual_results(site_id,attempt_id,record)
SELECT site_id,id,$5 FROM seo.template_visual_attempts
WHERE (site_id,task_id,id,candidate_sha256,batch_number)=($1,$2,$3,$4,$6)
AND COALESCE(batch_sha256,'')=$7 ON CONFLICT DO NOTHING`,
		task.site, task.task, attempt, result.Candidate, raw, result.Batch, result.BatchHash)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil || count != 1 {
		return ErrIntentClaimLost
	}
	if result.Status == "passed" && result.Batch > 0 && result.Batch == len(run.RouteBatches()) {
		if err := sealSEOTemplateBatchVisual(tx, run, task, result.Candidate); err != nil {
			if errors.Is(err, ErrSEOTemplateBatchExpired) {
				return errors.Join(err, tx.Commit())
			}
			return err
		}
	}
	return tx.Commit()
}
