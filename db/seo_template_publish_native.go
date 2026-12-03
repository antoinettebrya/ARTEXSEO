package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func (d *DB) SEOTemplateIsNative(ctx context.Context, site, task string) (bool, error) {
	var native bool
	err := d.QueryRowContext(ctx, `SELECT record ?| ARRAY['native_block','native_elementor'] FROM seo.template_implementation_runs
WHERE (site_id,task_id)=($1,$2)`, site, task).Scan(&native)
	return native, err
}

func (d *DB) SEONativeTemplateRelease(ctx context.Context, shared, intent int64, token, action string) (*wordpress.TemplateDeployment, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	var record []byte
	err = tx.q.QueryRowContext(ctx, `SELECT record FROM seo.template_native_releases
WHERE (site_id,task_id,action)=($1,$2,$3)`, task.site, task.task, action).Scan(&record)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out wordpress.TemplateDeployment
	if err := json.Unmarshal(record, &out); err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

// SEONativeTemplateReleaseRun reads the frozen dispatch input for an existing
// operation. Current write authority is checked separately by Prepare.
func (d *DB) SEONativeTemplateReleaseRun(ctx context.Context, site, task string) (*SEOTemplateImplementationRun, error) {
	return readSEOTemplateImplementationRun(ctx, d, site, task)
}

type SEONativeTemplatePublicProof struct {
	RenderHash     string                   `json:"render_sha256"`
	BodyHash       string                   `json:"body_sha256,omitempty"`
	NoIndex        bool                     `json:"noindex"`
	ComputedStyles []SEOTemplateFrameDigest `json:"computed_frames,omitempty"`
}

func (p SEONativeTemplatePublicProof) Valid() bool {
	return wordpress.ValidHash(p.RenderHash) && (p.BodyHash == "" || wordpress.ValidHash(p.BodyHash))
}

// The original public proof belongs to the immutable local reservation. It is
// deliberately outside the signed WordPress command.
func (d *DB) SEONativeTemplateOriginalPublic(ctx context.Context, site, task, operation string) (map[string]SEONativeTemplatePublicProof, error) {
	var raw []byte
	err := d.QueryRowContext(ctx, `SELECT COALESCE(record->'original_public','{}'::jsonb) FROM seo.template_native_releases
WHERE (site_id,task_id,action,operation_id)=($1,$2,'apply',$3)`, site, task, operation).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var original map[string]SEONativeTemplatePublicProof
	err = json.Unmarshal(raw, &original)
	return original, err
}

func (d *DB) PrepareSEONativeTemplateRelease(ctx context.Context, shared, intent int64, token, candidate string,
	op wordpress.TemplateDeployment, original map[string]SEONativeTemplatePublicProof) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	run, err := readSEOTemplateImplementationRun(ctx, tx.q, task.site, task.task)
	if err != nil {
		return err
	}
	if _, err := prepareSEOTemplateImplementation(ctx, tx.q, run.SEOTemplateImplementationRequest); err != nil {
		return err
	}
	impact := run.ImpactDigest()
	if !run.Policy.AutoPublish || run.Block == nil && run.Elementor == nil || op.Site != task.site || op.Task != task.task ||
		op.PolicyRevision != run.PolicyRevision || op.Theme != run.Policy.Theme ||
		op.Evidence.ImpactManifest != impact || !slices.Equal(op.Evidence.AffectedRoutes, run.Policy.Routes) ||
		(run.Impact != nil && op.Remote != run.Impact.Installation) ||
		!wordpress.ValidID(op.OperationID) || tx.Site.Status != "active" {
		return ErrSEOReleaseAuthority
	}
	var sourceVersion string
	if run.Block != nil {
		if op.ThemeVersion != run.Block.ThemeVersion || op.Adapter != wordpress.TemplateBlockAdapter {
			return ErrSEOReleaseAuthority
		}
		sourceVersion = run.Block.Version
	} else {
		if op.Adapter != wordpress.TemplateElementorAdapter {
			return ErrSEOReleaseAuthority
		}
		sourceVersion = run.Elementor.SourceHash
	}
	var revision int
	var expected, previewNative string
	var previewRaw []byte
	err = tx.q.QueryRowContext(ctx, `SELECT c.revision,c.record#>>'{changes,0,target_sha256}',COALESCE(preview.record->>'native_target_sha256',''),preview.record
FROM seo.template_candidates c JOIN seo.template_code_reviews review USING(site_id,task_id,revision)
JOIN seo.template_preview_results preview USING(site_id,task_id,revision)
JOIN seo.template_visual_attempts visual ON (visual.site_id,visual.task_id,visual.candidate_sha256)=(c.site_id,c.task_id,c.candidate_sha256) AND visual.batch_number=0
JOIN seo.template_visual_results result ON (result.site_id,result.attempt_id)=(visual.site_id,visual.id)
WHERE (c.site_id,c.task_id,c.candidate_sha256)=($1,$2,$3) AND review.verdict='passed'
AND result.record->>'status'='passed'
AND COALESCE(c.record->>'impact_manifest_sha256','')=$5
AND COALESCE(preview.record->>'impact_manifest_sha256','')=$5
AND COALESCE(result.record->>'impact_manifest_sha256','')=$5
AND 3=(SELECT count(*) FROM public.llm_profiles p WHERE p.seo_revoked_at IS NULL AND p.id IN (
 NULLIF(c.record#>>'{writer_profile,profile_id}','')::bigint,
 NULLIF(review.record#>>'{reviewer_profile,profile_id}','')::bigint,
 NULLIF(visual.profile->>'profile_id','')::bigint))
AND ($4 OR preview.created_at>clock_timestamp()-interval '20 minutes')
AND c.revision=(SELECT max(x.revision) FROM seo.template_candidates x WHERE (x.site_id,x.task_id)=(c.site_id,c.task_id))`,
		task.site, task.task, candidate, op.Parent != "" || run.UsesBatchedEvidence(), impact).Scan(&revision, &expected, &previewNative, &previewRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOReleaseAuthority
	}
	if err != nil {
		return err
	}
	if run.Elementor != nil {
		expected = previewNative
	}
	action := "apply"
	if op.Parent == "" {
		now, err := tx.Clock()
		if err != nil {
			return err
		}
		if err := requireSEOTemplateBatchEvidence(tx, run, task.task, candidate, op.Evidence.BatchEvidence, now); err != nil {
			return err
		}
		if op.TargetVersion != expected || op.BaseVersion != sourceVersion {
			return ErrSEOReleaseAuthority
		}
		if run.UsesBatchedEvidence() {
			var proof SEOTemplatePreviewProof
			if json.Unmarshal(previewRaw, &proof) != nil ||
				len(proof.Frames) != len(op.Evidence.Preview) || len(proof.OriginalPublic) != len(original) {
				return ErrSEOReleaseAuthority
			}
			for i, frame := range proof.Frames {
				if op.Evidence.Preview[i] != (wordpress.TemplatePreviewProof{Path: frame.Route, Width: frame.Width, Hash: frame.SHA}) {
					return ErrSEOReleaseAuthority
				}
			}
			for path, before := range proof.OriginalPublic {
				for _, frame := range proof.OriginalComputed {
					if frame.Route == path {
						before.ComputedStyles = append(before.ComputedStyles, frame)
					}
				}
				if wordpress.Digest(before) != wordpress.Digest(original[path]) {
					return ErrSEOReleaseAuthority
				}
			}
		}
	} else {
		action = "restore"
		var command, evidence []byte
		err := tx.q.QueryRowContext(ctx, `SELECT release.record,event.record FROM seo.template_native_releases release
JOIN seo.template_dispatches dispatch USING(site_id,operation_id,action)
JOIN seo.template_native_release_events event USING(site_id,operation_id)
WHERE (release.site_id,release.task_id,release.action,release.operation_id)=($1,$2,'apply',$3)
AND dispatch.state='readback_pending' AND dispatch.recover_until>clock_timestamp()
AND event.event='readback_pending'`, task.site, task.task, op.Parent).Scan(&command, &evidence)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSEOReleaseAuthority
		}
		if err != nil {
			return err
		}
		var parent wordpress.TemplateDeployment
		var receipt wordpress.TemplateDeploymentReceipt
		before := sourceVersion
		if run.Block != nil {
			before = run.Block.RawHash
		}
		if json.Unmarshal(command, &parent) != nil || json.Unmarshal(evidence, &receipt) != nil ||
			!receipt.Matches(parent) || parent.Evidence.ImpactManifest != impact ||
			wordpress.Digest(op.Evidence.BatchEvidence) != wordpress.Digest(parent.Evidence.BatchEvidence) ||
			op.BaseVersion != receipt.AfterVersion || op.TargetVersion != before {
			return ErrSEOReleaseAuthority
		}
	}
	if action == "apply" {
		if len(original) != len(op.Evidence.AffectedRoutes) {
			return ErrSEOReleaseAuthority
		}
		for _, route := range op.Evidence.AffectedRoutes {
			proof := original[route]
			if !proof.Valid() || len(proof.ComputedStyles) != 0 && len(proof.ComputedStyles) != 2 {
				return ErrSEOReleaseAuthority
			}
			for _, frame := range proof.ComputedStyles {
				if frame.Route != route || frame.Width != 1440 && frame.Width != 412 || len(frame.ComputedStyles) == 0 {
					return ErrSEOReleaseAuthority
				}
			}
			if len(proof.ComputedStyles) == 2 && proof.ComputedStyles[0].Width == proof.ComputedStyles[1].Width {
				return ErrSEOReleaseAuthority
			}
		}
	} else if len(original) != 0 {
		return ErrSEOReleaseAuthority
	}
	body, err := json.Marshal(struct {
		wordpress.TemplateDeployment
		OriginalPublic map[string]SEONativeTemplatePublicProof `json:"original_public,omitempty"`
	}{op, original})
	if err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_native_releases
(site_id,task_id,revision,operation_id,action,record) VALUES($1,$2,$3,$4,$5,$6)`, task.site, task.task, revision, op.OperationID, action, body)
	if err != nil {
		return err
	}
	if err := reserveSEOTemplateDispatch(tx, task, op.OperationID, "native", action); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) RecordSEONativeTemplateRelease(ctx context.Context, shared, intent int64, token, operation, event string, detail any) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_native_release_events(site_id,operation_id,event,record)
SELECT site_id,operation_id,$4,$5 FROM seo.template_native_releases WHERE (site_id,task_id,operation_id)=($1,$2,$3)
ON CONFLICT DO NOTHING`, task.site, task.task, operation, event, raw)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) CompleteSEONativeTemplateRestore(ctx context.Context, shared, intent int64, token, parent string, receipt wordpress.TemplateDeploymentReceipt) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	var body []byte
	err = tx.q.QueryRowContext(ctx, `SELECT record FROM seo.template_native_releases
WHERE (site_id,task_id,action,operation_id)=($1,$2,'restore',$3)`, task.site, task.task, receipt.OperationID).Scan(&body)
	if err != nil {
		return err
	}
	var restore wordpress.TemplateDeployment
	if err := json.Unmarshal(body, &restore); err != nil {
		return err
	}
	if restore.Parent == "" || restore.Parent != parent || !receipt.Matches(restore) {
		return ErrSEOReleaseAuthority
	}
	body, err = json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_native_release_events(site_id,operation_id,event,record)
VALUES($1,$2,'restored',$3) ON CONFLICT DO NOTHING`, task.site, restore.OperationID, body)
	if err != nil {
		return err
	}
	if err := settleSEOTemplateRestore(tx, task, "native", parent, restore.OperationID); err != nil {
		return err
	}
	return tx.Commit()
}
