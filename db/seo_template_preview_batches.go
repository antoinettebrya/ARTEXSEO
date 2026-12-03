package db

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

func (d *DB) NextSEOTemplatePreviewBatch(ctx context.Context, stage SEOClaimedWorkflowStage,
	prepared SEOReviewedTemplateCandidate) (int, []string, error) {
	run, candidate := prepared.Run, prepared.Candidate
	if !run.UsesBatchedEvidence() {
		return 0, run.Policy.Routes, nil
	}
	var count int
	var expired bool
	err := d.QueryRowContext(ctx, `SELECT count(*),COALESCE(
 min((record->>'valid_until_ms')::bigint)<=(EXTRACT(EPOCH FROM clock_timestamp())*1000)::bigint,false)
FROM seo.template_preview_batches
WHERE (site_id,task_id,revision,graph_revision)=($1,$2,$3,$4)`, stage.SiteID, stage.TaskID, candidate.Revision, stage.Generation).Scan(&count, &expired)
	if err != nil {
		return 0, nil, err
	}
	if expired {
		return 0, nil, ErrSEOTemplateBatchExpired
	}
	batches := run.RouteBatches()
	if count >= len(batches) {
		return 0, nil, ErrSEOTaskInput
	}
	return count + 1, batches[count], nil
}

func readSEOTemplatePreviewBatches(ctx context.Context, q seoTemplateDirectoryQuery, site, task, candidate string,
) ([]seoTemplatePreviewBatch, error) {
	rows, err := q.QueryContext(ctx, `SELECT b.record FROM seo.template_preview_batches b
JOIN seo.template_candidates c USING(site_id,task_id,revision)
JOIN seo.tasks t ON (t.site_id,t.id)=(b.site_id,b.task_id) AND t.workflow_revision=b.graph_revision
WHERE (b.site_id,b.task_id,c.candidate_sha256)=($1,$2,$3) ORDER BY b.batch_number`, site, task, candidate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batches []seoTemplatePreviewBatch
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		batch, err := decodeSEOTemplatePreviewBatch(raw)
		if err != nil {
			return nil, err
		}
		batches = append(batches, batch)
	}
	return batches, rows.Err()
}

func recordSEOTemplatePreviewBatch(tx *SEOBridgeTx, task lockedSEOWorkflow, intent int64,
	run *SEOTemplateImplementationRun, revision int, routes []string, packet SEOTemplateRenderedPreview,
	proof SEOTemplatePreviewProof, requiredStyles map[string]string) (SEOTemplatePreviewProof, error) {
	var pending SEOTemplatePreviewProof
	now, err := tx.Clock()
	if err != nil {
		return pending, err
	}
	validUntil := packet.BatchStarted.Add(seoTemplateBatchLifetime).UnixMilli()
	if packet.BatchStarted.IsZero() || packet.BatchStarted.After(now.Add(time.Second)) || validUntil <= now.UnixMilli() ||
		len(proof.OriginalPublic) != len(routes) {
		return pending, ErrSEOTaskInput
	}
	for _, route := range routes {
		if !proof.OriginalPublic[route].Valid() {
			return pending, ErrSEOTaskInput
		}
	}
	past, err := readSEOTemplatePreviewBatches(tx.ctx, tx.q, task.site, task.task, proof.Candidate)
	if err != nil {
		return pending, err
	}
	if packet.BatchNumber != len(past)+1 {
		return pending, ErrSEOTaskInput
	}
	for i, source := range past {
		if source.ValidUntilMS <= now.UnixMilli() {
			return pending, ErrSEOTemplateBatchExpired
		}
		if !source.matches(run, i+1, proof.Candidate, proof.Target, now) || source.Proof.NativeTarget != proof.NativeTarget ||
			source.Proof.WordPressVersion != proof.WordPressVersion || wordpress.Digest(source.Proof.StyleProbes) != wordpress.Digest(proof.StyleProbes) {
			return pending, ErrSEOReleaseAuthority
		}
		validUntil = min(validUntil, source.ValidUntilMS)
	}
	record := seoTemplatePreviewBatch{Number: packet.BatchNumber, Routes: routes, Proof: proof, Policy: run.PolicyRevision,
		Connection: run.Connection, ConnectionRevision: run.ConnectionRevision, Installation: run.Impact.Installation,
		Source: run.SourceHash, ValidUntilMS: validUntil}
	raw, err := json.Marshal(record)
	if err != nil {
		return pending, err
	}
	if _, err := tx.q.ExecContext(tx.ctx, `INSERT INTO seo.template_preview_batches
(site_id,task_id,revision,batch_number,stage_id,graph_revision,record)
VALUES($1,$2,$3,$4,(SELECT id FROM seo.task_stages WHERE shared_intent_id=$5),$6,$7)`,
		task.site, task.task, revision, packet.BatchNumber, intent, task.generation, raw); err != nil {
		return pending, err
	}
	for i, frame := range packet.Captures {
		if _, err := tx.q.ExecContext(tx.ctx, `INSERT INTO seo.template_preview_batch_frames
(site_id,task_id,revision,batch_number,route,width,sha256,image) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
			task.site, task.task, revision, packet.BatchNumber, frame.Route, frame.Width, proof.Frames[i].SHA, frame.Screenshot); err != nil {
			return pending, err
		}
	}
	if packet.BatchNumber < len(run.RouteBatches()) {
		return pending, tx.Commit()
	}

	aggregate := proof
	aggregate.Frames, aggregate.OriginalComputed = nil, nil
	aggregate.OriginalPublic = make(map[string]SEONativeTemplatePublicProof)
	aggregate.OriginalStyles = make(map[string][]wordpress.TemplateStylesheetProof)
	checks := make([]string, 0, len(past)+1)
	matched := make(map[string]bool)
	for _, batch := range append(past, record) {
		aggregate.Frames = append(aggregate.Frames, batch.Proof.Frames...)
		aggregate.OriginalComputed = append(aggregate.OriginalComputed, batch.Proof.OriginalComputed...)
		maps.Copy(aggregate.OriginalPublic, batch.Proof.OriginalPublic)
		maps.Copy(aggregate.OriginalStyles, batch.Proof.OriginalStyles)
		checks = append(checks, batch.digest())
		for _, frame := range batch.Proof.Frames {
			for _, style := range frame.Stylesheets {
				matched[style.Path] = true
			}
		}
	}
	if !aggregate.hasApplicableBatchStyles() {
		return pending, ErrSEOTemplateStyleRelationship
	}
	if len(matched) != len(requiredStyles) {
		return pending, ErrSEOTaskInput
	}
	aggregate.StaticProof = wordpress.Digest(checks)
	raw, err = json.Marshal(aggregate)
	if err != nil {
		return pending, err
	}
	if _, err := tx.q.ExecContext(tx.ctx, `INSERT INTO seo.template_preview_results
(site_id,task_id,revision,stage_id,record) VALUES($1,$2,$3,(SELECT id FROM seo.task_stages WHERE shared_intent_id=$4),$5)`,
		task.site, task.task, revision, intent, raw); err != nil {
		return pending, err
	}
	if _, err := tx.q.ExecContext(tx.ctx, `INSERT INTO seo.template_preview_frames(site_id,task_id,revision,route,width,sha256,image)
SELECT site_id,task_id,revision,route,width,sha256,image FROM seo.template_preview_batch_frames
WHERE (site_id,task_id,revision)=($1,$2,$3)`, task.site, task.task, revision); err != nil {
		return pending, err
	}
	return aggregate, tx.Commit()
}
