package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

const SEOTemplatePublishStage = "template_publish"

type SEOTemplateFileRelease struct {
	Workers            []themeartifact.RemoteScope                    `json:"remote_workers,omitempty"`
	Artifact           themeartifact.Artifact                         `json:"artifact"`
	Payload            string                                         `json:"payload_sha256"`
	Signed             string                                         `json:"signature"`
	Connection         string                                         `json:"connection_id"`
	ConnectionRevision int                                            `json:"connection_revision"`
	OriginalPublic     map[string]string                              `json:"original_public_projection,omitempty"`
	OriginalStyles     map[string][]wordpress.TemplateStylesheetProof `json:"original_styles,omitempty"`
	OriginalComputed   map[string][]SEOTemplateFrameDigest            `json:"original_computed_frames,omitempty"`
	OriginalObserved   map[string]SEONativeTemplatePublicProof        `json:"original_public_observations,omitempty"`
}

// BindClassicBatchBaseline copies the original public evidence from the same
// immutable preview approved for the signed candidate and full impact scope.
func (op *SEOTemplateFileRelease) BindClassicBatchBaseline(proof SEOTemplatePreviewProof, routes []string) error {
	artifact := op.Artifact
	coverage := artifact.Evidence.BatchEvidence
	if coverage == nil || proof.Candidate != coverage.Candidate || proof.ImpactManifest != artifact.TemplateEvidence ||
		!coverage.Valid(routes, proof.ImpactManifest) || proof.Target != artifact.Target ||
		proof.StaticProof != artifact.Evidence.StaticCheck || proof.WordPressVersion != artifact.Evidence.NativeVersion ||
		len(proof.OriginalPublic) != len(routes) || len(proof.Frames) != len(routes)*2 ||
		len(artifact.Evidence.Checks) != len(routes) {
		return ErrSEOReleaseAuthority
	}

	frames := make(map[seoTemplateStyleSlot]SEOTemplateFrameDigest, len(proof.Frames))
	for _, frame := range proof.Frames {
		slot := seoTemplateStyleSlot{frame.Route, frame.Width}
		if _, exists := frames[slot]; exists || frame.Width != 1440 && frame.Width != 412 {
			return ErrSEOReleaseAuthority
		}
		frames[slot] = frame
	}
	originalFrames := make(map[seoTemplateStyleSlot]SEOTemplateFrameDigest, len(proof.OriginalComputed))
	computed := make(map[string][]SEOTemplateFrameDigest)
	for _, frame := range proof.OriginalComputed {
		slot := seoTemplateStyleSlot{frame.Route, frame.Width}
		if _, exists := originalFrames[slot]; exists || len(frame.ComputedStyles) == 0 {
			return ErrSEOReleaseAuthority
		}
		originalFrames[slot] = frame
		computed[frame.Route] = append(computed[frame.Route], frame)
	}

	for i, route := range routes {
		observed, ok := proof.OriginalPublic[route]
		if !ok || !observed.Valid() || len(observed.ComputedStyles) != 0 {
			return ErrSEOReleaseAuthority
		}
		check := artifact.Evidence.Checks[i]
		desktop := frames[seoTemplateStyleSlot{route, 1440}]
		mobile := frames[seoTemplateStyleSlot{route, 412}]
		if check.Route != route || !wordpress.ValidHash(check.Source) || desktop.TemplateHash != check.Source ||
			mobile.TemplateHash != check.Source || !wordpress.ValidHash(check.At1440) || !wordpress.ValidHash(check.At412) ||
			desktop.SHA != check.At1440 || mobile.SHA != check.At412 {
			return ErrSEOReleaseAuthority
		}
		for _, frame := range []SEOTemplateFrameDigest{desktop, mobile} {
			if !proof.RequiredFrameStylesObserved(frame) {
				return ErrSEOReleaseAuthority
			}
			slot := seoTemplateStyleSlot{route, frame.Width}
			original, captured := originalFrames[slot]
			probes := frame.OriginalStyleProbes(proof.StyleProbes)
			if captured != (len(probes) > 0) || !slices.EqualFunc(probes, original.ComputedStyles, sameSEOStyleObservation) {
				return ErrSEOReleaseAuthority
			}
			for _, requirement := range frame.StyleRequirements {
				if !slices.Contains(original.ComputedStyles, requirement.Before) {
					return ErrSEOReleaseAuthority
				}
			}
			delete(originalFrames, slot)
		}
	}
	if len(originalFrames) != 0 || !matchesClassicOriginalStylesheets(artifact.Changes, proof.OriginalStyles, proof.OriginalPublic) {
		return ErrSEOReleaseAuthority
	}
	op.OriginalObserved = maps.Clone(proof.OriginalPublic)
	op.OriginalStyles = maps.Clone(proof.OriginalStyles)
	op.OriginalComputed = computed
	return nil
}

// RestoreClassicBatchBaseline reads the typed evidence from the immutable
// preview for reservations that used the older render-digest contract.
func (op *SEOTemplateFileRelease) RestoreClassicBatchBaseline(proof SEOTemplatePreviewProof, routes []string) error {
	if op.Artifact.Evidence.BatchEvidence == nil || len(op.OriginalObserved) != 0 && len(op.OriginalPublic) == 0 {
		return nil
	}
	archived := SEOTemplateFileRelease{Artifact: op.Artifact}
	if err := archived.BindClassicBatchBaseline(proof, routes); err != nil {
		return err
	}
	if len(op.OriginalPublic) != len(archived.OriginalObserved) || !op.sameClassicBatchStyles(archived) {
		return ErrSEOReleaseAuthority
	}
	for route, original := range archived.OriginalObserved {
		if op.OriginalPublic[route] != original.RenderHash {
			return ErrSEOReleaseAuthority
		}
	}
	op.OriginalObserved = archived.OriginalObserved
	return nil
}

func (op SEOTemplateFileRelease) sameClassicBatchBaseline(expected SEOTemplateFileRelease) bool {
	return maps.EqualFunc(op.OriginalObserved, expected.OriginalObserved, func(a, b SEONativeTemplatePublicProof) bool {
		return a.RenderHash == b.RenderHash && a.BodyHash == b.BodyHash && a.NoIndex == b.NoIndex && len(a.ComputedStyles) == 0
	}) && op.sameClassicBatchStyles(expected)
}

func (op SEOTemplateFileRelease) sameClassicBatchStyles(expected SEOTemplateFileRelease) bool {
	return maps.EqualFunc(op.OriginalStyles, expected.OriginalStyles, slices.Equal) &&
		maps.EqualFunc(op.OriginalComputed, expected.OriginalComputed, func(a, b []SEOTemplateFrameDigest) bool {
			return wordpress.Digest(a) == wordpress.Digest(b)
		})
}

func matchesClassicOriginalStylesheets(changes []themeartifact.Change, assets map[string][]wordpress.TemplateStylesheetProof,
	observations map[string]SEONativeTemplatePublicProof) bool {
	required := make(map[string]string)
	for _, change := range changes {
		if strings.HasSuffix(change.Path, ".css") {
			required[change.Path] = change.Before
		}
	}
	observed := make(map[string]struct{}, len(required))
	for route, styles := range assets {
		if _, ok := observations[route]; !ok || len(styles) == 0 {
			return false
		}
		seen := make(map[string]struct{}, len(styles))
		for _, style := range styles {
			if _, duplicate := seen[style.Path]; duplicate || !style.Valid() || required[style.Path] != style.Hash {
				return false
			}
			seen[style.Path] = struct{}{}
			observed[style.Path] = struct{}{}
		}
	}
	return len(observed) == len(required)
}

// OriginalStyleProbes describes both the previous and the candidate selectors
// that must be measured on the original page for an exact restoration.
func (frame SEOTemplateFrameDigest) OriginalStyleProbes(probes []wordpress.TemplateComputedStyle) []wordpress.TemplateComputedStyle {
	var original []wordpress.TemplateComputedStyle
	add := func(probe wordpress.TemplateComputedStyle) {
		if !slices.ContainsFunc(original, func(existing wordpress.TemplateComputedStyle) bool {
			return existing.Selector == probe.Selector && existing.Property == probe.Property
		}) {
			original = append(original, wordpress.TemplateComputedStyle{Selector: probe.Selector, Property: probe.Property})
		}
	}
	for i, style := range frame.ComputedStyles {
		add(style)
		if i < len(frame.StyleRequirements) {
			add(frame.StyleRequirements[i].Before)
		} else if i < len(probes) && probes[i].OriginalSelector != "" {
			style.Selector = probes[i].OriginalSelector
			add(style)
		}
	}
	return original
}

func (d *DB) SEOTemplateVisualEvidence(ctx context.Context, site, task, candidate string) (SEOProfileRef, SEOTemplateVisualResult, error) {
	var model SEOProfileRef
	var result SEOTemplateVisualResult
	var ref, raw []byte
	err := d.QueryRowContext(ctx, `SELECT a.profile,r.record FROM seo.template_visual_attempts a
JOIN seo.template_visual_results r ON (r.site_id,r.attempt_id)=(a.site_id,a.id)
WHERE (a.site_id,a.task_id,a.candidate_sha256)=($1,$2,$3) AND a.batch_number=0 AND r.record->>'status'='passed'`, site, task, candidate).Scan(&ref, &raw)
	if err == nil {
		err = errors.Join(json.Unmarshal(ref, &model), json.Unmarshal(raw, &result))
	}
	return model, result, err
}

func (d *DB) SEOTemplateFileRelease(ctx context.Context, shared, intent int64, token string) (*SEOTemplateFileRelease, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return nil, err
	}
	defer tx.Close()
	var out SEOTemplateFileRelease
	var raw []byte
	err = tx.q.QueryRowContext(ctx, `SELECT record FROM seo.template_file_releases WHERE (site_id,task_id)=($1,$2)`, task.site, task.task).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, tx.Commit()
}

func (d *DB) AuthorizeSEOTemplateFileRelease(ctx context.Context, shared, intent int64, token string,
	candidate string, op SEOTemplateFileRelease) error {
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
	now, err := tx.Clock()
	if err != nil {
		return err
	}
	a := op.Artifact
	if !slices.Equal(op.Workers, run.Workers) {
		return ErrSEOReleaseAuthority
	}
	impact := run.ImpactDigest()
	adapter := themeartifact.ClassicAdapter
	if impact != "" {
		adapter = themeartifact.ClassicDirectoryAdapter
	}
	if run.UsesBatchedEvidence() {
		adapter = themeartifact.ClassicBatchedAdapter
	}
	if err := requireSEOTemplateBatchEvidence(tx, run, task.task, candidate, a.Evidence.BatchEvidence, now); err != nil {
		return err
	}
	policy := themeartifact.Policy{Site: task.site, Theme: run.Policy.Theme, Revision: run.PolicyRevision,
		Routes: run.Policy.Routes, Files: run.Policy.Files}
	if !run.Policy.AutoPublish || op.Connection != run.Connection || op.ConnectionRevision != run.ConnectionRevision || !wordpress.ValidHash(op.Signed) || a.Task != task.task || a.Source != run.SourceHash ||
		a.Adapter != adapter || (impact != "" && a.TemplateEvidence != impact) || len(a.Evidence.Checks) != len(run.Policy.Routes) ||
		!wordpress.ValidID(a.ID) || a.Validate(policy, now) != nil || op.Payload != wordpress.Digest(a) {
		return ErrSEOReleaseAuthority
	}
	var revision int
	var previewRaw []byte
	err = tx.q.QueryRowContext(ctx, `SELECT c.revision,preview.record FROM seo.template_candidates c
JOIN seo.template_code_reviews review USING(site_id,task_id,revision)
JOIN seo.template_preview_results preview USING(site_id,task_id,revision)
JOIN seo.template_visual_attempts visual ON (visual.site_id,visual.task_id,visual.candidate_sha256)=(c.site_id,c.task_id,c.candidate_sha256) AND visual.batch_number=0
JOIN seo.template_visual_results result ON (result.site_id,result.attempt_id)=(visual.site_id,visual.id)
WHERE (c.site_id,c.task_id,c.candidate_sha256)=($1,$2,$3) AND review.verdict='passed'
AND result.record->>'status'='passed'
AND COALESCE(c.record->>'impact_manifest_sha256','')=$6
AND COALESCE(preview.record->>'impact_manifest_sha256','')=$6
AND COALESCE(result.record->>'impact_manifest_sha256','')=$6
AND 3=(SELECT count(*) FROM public.llm_profiles p WHERE p.seo_revoked_at IS NULL AND p.id IN (
 NULLIF(c.record#>>'{writer_profile,profile_id}','')::bigint,
 NULLIF(review.record#>>'{reviewer_profile,profile_id}','')::bigint,
 NULLIF(visual.profile->>'profile_id','')::bigint)) AND c.record->>'target_manifest_sha256'=$4
AND preview.record->>'static_validation_sha256'=$5 AND ($7 OR preview.created_at>clock_timestamp()-interval '20 minutes')
AND c.revision=(SELECT max(x.revision) FROM seo.template_candidates x WHERE (x.site_id,x.task_id)=(c.site_id,c.task_id))`,
		task.site, task.task, candidate, a.Target, a.Evidence.StaticCheck, impact, run.UsesBatchedEvidence()).Scan(&revision, &previewRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSEOReleaseAuthority
	}
	if err != nil {
		return err
	}
	if run.UsesBatchedEvidence() {
		var proof SEOTemplatePreviewProof
		if json.Unmarshal(previewRaw, &proof) != nil {
			return ErrSEOReleaseAuthority
		}
		expected := SEOTemplateFileRelease{Artifact: a}
		if err := expected.BindClassicBatchBaseline(proof, run.Policy.Routes); err != nil {
			return err
		}
		if len(op.OriginalPublic) != 0 || !op.sameClassicBatchBaseline(expected) {
			return ErrSEOReleaseAuthority
		}
	}
	raw, err := json.Marshal(op)
	if err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_file_releases
(site_id,task_id,revision,operation_id,record) VALUES($1,$2,$3,$4,$5)`, task.site, task.task, revision, a.ID, raw)
	if err != nil {
		return err
	}
	if err := reserveSEOTemplateDispatch(tx, task, a.ID, "file", "apply"); err != nil {
		return err
	}
	if len(op.Workers) > 1 {
		if err := reserveSEOTemplateWorkers(tx, task, a.ID, op.Workers); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) RecordSEOTemplateFileRelease(ctx context.Context, shared, intent int64, token string,
	event string, detail any) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_file_release_events(site_id,task_id,event,record)
VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, task.site, task.task, event, raw)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// CompleteSEOTemplateFileApply records final evidence in the same leased
// transaction as the dispatch status and required-node readback gate.
func (d *DB) CompleteSEOTemplateFileApply(ctx context.Context, shared, intent int64, token, operation string, report any) error {
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	return d.recordSEOTemplateDispatch(ctx, shared, intent, token, operation, "apply", "verified", "template_release_verified", raw)
}

func (d *DB) RestoreSEOTemplateFileRelease(ctx context.Context, shared, intent int64, token string, operation string, receipt themeartifact.Receipt) error {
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
	if !run.Policy.AutoPublish || tx.Site.Status != "active" || receipt.Operation != operation {
		return ErrSEOReleaseAuthority
	}
	switch receipt.State {
	case "applied", "restoring":
	case "partial":
		if err := requireSEOTemplateWorkerPartial(tx, task, operation, receipt); err != nil {
			return err
		}
	default:
		return ErrSEOReleaseAuthority
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	res, err := tx.q.ExecContext(ctx, `INSERT INTO seo.template_file_release_events(site_id,task_id,event,record)
SELECT site_id,task_id,'restore',$4 FROM seo.template_file_releases WHERE (site_id,task_id,operation_id)=($1,$2,$3)
ON CONFLICT DO NOTHING`, task.site, task.task, operation, raw)
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil {
		return err
	} else if count == 1 {
		if err := reserveSEOTemplateDispatch(tx, task, operation, "file", "restore"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) CompleteSEOTemplateFileRestore(ctx context.Context, shared, intent int64, token string, receipt themeartifact.Receipt) error {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return err
	}
	defer tx.Close()
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO seo.template_file_release_events(site_id,task_id,event,record)
SELECT site_id,task_id,'restored',$4::jsonb FROM seo.template_file_releases
WHERE (site_id,task_id,operation_id)=($1,$2,$3)
ON CONFLICT DO NOTHING`, task.site, task.task, receipt.Operation, body)
	if err != nil {
		return err
	}
	complete, err := reconcileSEOTemplateFileRestore(tx, task, receipt.Operation)
	if err != nil {
		return err
	}
	if !complete {
		return ErrSEOReleaseAuthority
	}
	return tx.Commit()
}

// ReconcileSEOTemplateFileRestore completes an interrupted legacy settlement
// using the already verified restore evidence. It performs no remote operation.
func (d *DB) ReconcileSEOTemplateFileRestore(ctx context.Context, shared, intent int64, token, operation string) (bool, error) {
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePublishStage)
	if err != nil {
		return false, err
	}
	defer tx.Close()
	complete, err := reconcileSEOTemplateFileRestore(tx, task, operation)
	if err != nil || !complete {
		return false, err
	}
	return true, tx.Commit()
}

func reconcileSEOTemplateFileRestore(tx *SEOBridgeTx, task lockedSEOWorkflow, operation string) (bool, error) {
	var verified bool
	err := tx.q.QueryRowContext(tx.ctx, `SELECT EXISTS (
SELECT 1 FROM seo.template_file_releases r JOIN seo.template_file_release_events e USING(site_id,task_id)
WHERE (r.site_id,r.task_id,r.operation_id,e.event)=($1,$2,$3,'restored')
AND e.record->>'operation_id'=r.operation_id::text AND e.record->>'status'='restored'
AND e.record->>'payload_sha256'=r.record->>'payload_sha256'
AND e.record->>'source_manifest_sha256'=r.record#>>'{artifact,source_manifest_sha256}'
AND e.record->>'target_manifest_sha256'=r.record#>>'{artifact,target_manifest_sha256}')`, task.site, task.task, operation).Scan(&verified)
	if err != nil || !verified {
		return false, err
	}
	return true, settleSEOTemplateRestore(tx, task, "file", operation, operation)
}
