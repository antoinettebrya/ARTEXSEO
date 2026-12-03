package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

const SEOTemplateVisualStage = "template_visual_qa"

type SEOTemplateVisualWork struct {
	AttemptID string
	Frames    []SEOTemplateRenderCapture
	Result    *SEOTemplateVisualResult
}

type SEOTemplateVisualResult struct {
	Status         string `json:"status"`
	Candidate      string `json:"candidate_sha256"`
	Reason         string `json:"reason"`
	RequestID      string `json:"request_id,omitempty"`
	InputTokens    int    `json:"input_tokens"`
	OutputTokens   int    `json:"output_tokens"`
	ImpactManifest string `json:"impact_manifest_sha256,omitempty"`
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
WHERE (a.site_id,a.task_id,a.candidate_sha256)=($1,$2,$3)`, task.site, task.task, candidate).Scan(&raw)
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
	rows, err := tx.q.QueryContext(ctx, `SELECT f.route,f.width,f.image
FROM seo.template_preview_frames f JOIN seo.template_preview_results v USING(site_id,task_id,revision)
WHERE (v.site_id,v.task_id)=($1,$2) AND v.record->>'candidate_sha256'=$3
AND COALESCE(v.record->>'impact_manifest_sha256','')=$4 ORDER BY f.route,f.width DESC`,
		task.site, task.task, candidate, impact)
	if err != nil {
		return work, err
	}
	for rows.Next() {
		var frame SEOTemplateRenderCapture
		if err := rows.Scan(&frame.Route, &frame.Width, &frame.Screenshot); err != nil {
			rows.Close()
			return work, err
		}
		work.Frames = append(work.Frames, frame)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(work.Frames) != 2*len(run.Policy.Routes) {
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
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_visual_attempts(site_id,id,task_id,candidate_sha256,profile)
VALUES($1,$2,$3,$4,$5)`, task.site, work.AttemptID, task.task, candidate, raw)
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
	if run.ImpactDigest() != result.ImpactManifest {
		return ErrSEOReleaseAuthority
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	updated, err := tx.q.ExecContext(ctx, `INSERT INTO seo.template_visual_results(site_id,attempt_id,record)
SELECT site_id,id,$5 FROM seo.template_visual_attempts
WHERE (site_id,task_id,id,candidate_sha256)=($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
		task.site, task.task, attempt, result.Candidate, raw)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err != nil || count != 1 {
		return ErrIntentClaimLost
	}
	return tx.Commit()
}
