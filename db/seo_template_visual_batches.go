package db

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/google/uuid"
)

type seoTemplateBatchReview struct {
	ID      string
	Hash    string
	Number  int
	Profile json.RawMessage
	Result  *SEOTemplateVisualResult
}

func readSEOTemplateBatchReviews(ctx context.Context, q seoTemplateDirectoryQuery, site, task, candidate string) ([]seoTemplateBatchReview, error) {
	rows, err := q.QueryContext(ctx, `SELECT a.id,a.batch_sha256,a.batch_number,a.profile,r.record
FROM seo.template_visual_attempts a LEFT JOIN seo.template_visual_results r ON (r.site_id,r.attempt_id)=(a.site_id,a.id)
WHERE (a.site_id,a.task_id,a.candidate_sha256)=($1,$2,$3) AND a.batch_number>0
ORDER BY a.batch_number`, site, task, candidate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []seoTemplateBatchReview
	for rows.Next() {
		var review seoTemplateBatchReview
		var raw []byte
		if err := rows.Scan(&review.ID, &review.Hash, &review.Number, &review.Profile, &raw); err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &review.Result); err != nil {
				return nil, err
			}
		}
		out = append(out, review)
	}
	return out, rows.Err()
}

func verifiedSEOTemplatePreviewBatches(ctx context.Context, q seoTemplateDirectoryQuery, run *SEOTemplateImplementationRun,
	task, candidate string, now time.Time) ([]seoTemplatePreviewBatch, error) {
	batches, err := readSEOTemplatePreviewBatches(ctx, q, run.Site, task, candidate)
	if err != nil {
		return nil, err
	}
	if len(batches) == 0 || len(batches) != len(run.RouteBatches()) {
		return nil, ErrSEOReleaseAuthority
	}
	for i, batch := range batches {
		if batch.ValidUntilMS <= now.UnixMilli() {
			return nil, ErrSEOTemplateBatchExpired
		}
		if !batch.matches(run, i+1, candidate, batches[0].Proof.Target, now) {
			return nil, ErrSEOReleaseAuthority
		}
	}
	return batches, nil
}

func nextSEOTemplateVisualBatch(tx *SEOBridgeTx, run *SEOTemplateImplementationRun, task lockedSEOWorkflow,
	candidate string, profile SEOProfileRef) (seoTemplatePreviewBatch, *SEOTemplateVisualResult, error) {
	var next seoTemplatePreviewBatch
	now, err := tx.Clock()
	if err != nil {
		return next, nil, err
	}
	batches, err := verifiedSEOTemplatePreviewBatches(tx.ctx, tx.q, run, task.task, candidate, now)
	if err != nil {
		return next, nil, err
	}
	reviews, err := readSEOTemplateBatchReviews(tx.ctx, tx.q, task.site, task.task, candidate)
	if err != nil {
		return next, nil, err
	}
	if len(reviews) >= len(batches) {
		return next, nil, ErrSEOReleaseAuthority
	}
	for i, review := range reviews {
		var frozen SEOProfileRef
		if review.Number != i+1 || review.Hash != batches[i].digest() || json.Unmarshal(review.Profile, &frozen) != nil {
			return next, nil, ErrSEOReleaseAuthority
		}
		if frozen.ProfileID != profile.ProfileID || frozen.ProfileRevision != profile.ProfileRevision {
			return next, nil, ErrSEOModelUnavailable
		}
		if review.Result == nil {
			return next, &SEOTemplateVisualResult{Status: "unknown", Candidate: candidate,
				Reason: "template_visual_delivery_unknown", ImpactManifest: run.ImpactDigest()}, nil
		}
		if review.Result.Status != "passed" {
			return next, review.Result, nil
		}
	}
	return batches[len(reviews)], nil, nil
}

func collectSEOTemplateBatchEvidence(ctx context.Context, q seoTemplateDirectoryQuery, run *SEOTemplateImplementationRun,
	task, candidate string, now time.Time) (*templateproof.Coverage, []seoTemplateBatchReview, error) {
	if !run.UsesBatchedEvidence() {
		return nil, nil, nil
	}
	batches, err := verifiedSEOTemplatePreviewBatches(ctx, q, run, task, candidate, now)
	if err != nil {
		return nil, nil, err
	}
	reviews, err := readSEOTemplateBatchReviews(ctx, q, run.Site, task, candidate)
	if err != nil {
		return nil, nil, err
	}
	if len(reviews) != len(batches) {
		return nil, nil, ErrSEOReleaseAuthority
	}
	out := &templateproof.Coverage{Contract: templateproof.Contract, Candidate: candidate,
		ImpactManifest: run.ImpactDigest(), ValidUntilMS: batches[0].ValidUntilMS}
	for i, batch := range batches {
		review, hash := reviews[i], batch.digest()
		result := review.Result
		if review.Number != batch.Number || hash != review.Hash || !slices.Equal(review.Profile, reviews[0].Profile) ||
			result == nil || result.Status != "passed" || result.Batch != batch.Number || result.BatchHash != hash ||
			result.Candidate != candidate || result.ImpactManifest != run.ImpactDigest() {
			return nil, nil, ErrSEOReleaseAuthority
		}
		out.ValidUntilMS = min(out.ValidUntilMS, batch.ValidUntilMS)
		out.Batches = append(out.Batches, templateproof.Batch{Number: batch.Number, Routes: batch.Routes,
			Hash: wordpress.Digest(struct {
				Preview string
				Review  *SEOTemplateVisualResult
			}{hash, result}), VisualQA: review.ID})
	}
	if !out.Valid(run.Policy.Routes, run.ImpactDigest()) || !out.ValidAt(now) {
		return nil, nil, ErrSEOReleaseAuthority
	}
	return out, reviews, nil
}

func sealSEOTemplateBatchVisual(tx *SEOBridgeTx, run *SEOTemplateImplementationRun, task lockedSEOWorkflow, candidate string) error {
	now, err := tx.Clock()
	if err != nil {
		return err
	}
	_, reviews, err := collectSEOTemplateBatchEvidence(tx.ctx, tx.q, run, task.task, candidate, now)
	if err != nil {
		return err
	}
	result := SEOTemplateVisualResult{Status: "passed", Candidate: candidate, ImpactManifest: run.ImpactDigest(),
		Reason: "必需路由的双视口预览均通过独立视觉审核"}
	for _, review := range reviews {
		result.InputTokens += review.Result.InputTokens
		result.OutputTokens += review.Result.OutputTokens
	}
	remaining, err := remainingSEOTemplateVisualBudget(tx, task)
	if err != nil {
		return err
	}
	if remaining < 0 {
		return ErrSEOTemplateVisualBudget
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	id := uuid.NewString()
	if _, err := tx.q.ExecContext(tx.ctx, `INSERT INTO seo.template_visual_attempts
(site_id,id,task_id,candidate_sha256,profile) VALUES($1,$2,$3,$4,$5)`,
		task.site, id, task.task, candidate, reviews[0].Profile); err != nil {
		return err
	}
	_, err = tx.q.ExecContext(tx.ctx, `INSERT INTO seo.template_visual_results
(site_id,attempt_id,record) VALUES($1,$2,$3)`, task.site, id, raw)
	return err
}

func remainingSEOTemplateVisualBudget(tx *SEOBridgeTx, task lockedSEOWorkflow) (int, error) {
	var remaining int
	err := tx.q.QueryRowContext(tx.ctx, `SELECT (workflow_models#>>'{seo_visual_qa,budget,task_tokens}')::int
 - COALESCE((SELECT sum(actual_tokens) FROM seo.task_stages
 WHERE (site_id,seo_task_id)=(t.site_id,t.id) AND stage_type<>'template_visual_qa'),0)
 - COALESCE((SELECT sum(GREATEST((r.record->>'input_tokens')::int,0)+GREATEST((r.record->>'output_tokens')::int,0))
 FROM seo.template_visual_attempts a JOIN seo.template_visual_results r ON (r.site_id,r.attempt_id)=(a.site_id,a.id)
 WHERE (a.site_id,a.task_id)=(t.site_id,t.id) AND a.batch_number>0),0)
FROM seo.tasks t WHERE (site_id,id)=($1,$2)`, task.site, task.task).Scan(&remaining)
	return remaining, err
}

func (d *DB) SEOTemplateBatchEvidence(ctx context.Context, run *SEOTemplateImplementationRun,
	task, candidate string) (*templateproof.Coverage, error) {
	coverage, _, err := collectSEOTemplateBatchEvidence(ctx, d, run, task, candidate, time.Now())
	return coverage, err
}

func requireSEOTemplateBatchEvidence(tx *SEOBridgeTx, run *SEOTemplateImplementationRun, task, candidate string,
	signed *templateproof.Coverage, now time.Time) error {
	required, _, err := collectSEOTemplateBatchEvidence(tx.ctx, tx.q, run, task, candidate, now)
	if err != nil {
		return err
	}
	if (required == nil) != (signed == nil) || required != nil && wordpress.Digest(required) != wordpress.Digest(signed) {
		return ErrSEOReleaseAuthority
	}
	return nil
}
