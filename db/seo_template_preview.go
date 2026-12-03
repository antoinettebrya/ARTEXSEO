package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
)

const SEOTemplatePreviewStage = "template_preview"

type SEOTemplateRenderCapture struct {
	Route          string `json:"route"`
	Width          int    `json:"width"`
	TemplateHash   string `json:"template_sha256"`
	Screenshot     []byte `json:"screenshot"`
	PublicBodyHash string `json:"public_body_sha256,omitempty"`
}

type SEOTemplateRenderedPreview struct {
	Contract         string                      `json:"contract_version"`
	Candidate        string                      `json:"candidate_sha256"`
	Target           string                      `json:"target_manifest_sha256"`
	WordPressVersion string                      `json:"wordpress_version"`
	StaticProof      string                      `json:"static_validation_sha256"`
	Checks           []string                    `json:"checks"`
	Captures         []SEOTemplateRenderCapture  `json:"captures"`
	Failures         []SEOTemplatePreviewFailure `json:"failures,omitempty"`
	NativeTarget     string                      `json:"native_target_sha256,omitempty"`
}

type SEOTemplatePreviewFailure struct {
	Route  string `json:"route,omitempty"`
	Check  string `json:"check"`
	Detail string `json:"detail"`
}

type SEOTemplatePreviewProof struct {
	Candidate        string                   `json:"candidate_sha256"`
	Target           string                   `json:"target_manifest_sha256"`
	WordPressVersion string                   `json:"wordpress_version"`
	StaticProof      string                   `json:"static_validation_sha256"`
	Checks           []string                 `json:"checks"`
	Frames           []SEOTemplateFrameDigest `json:"frames"`
	NativeTarget     string                   `json:"native_target_sha256,omitempty"`
}

type SEOTemplateFrameDigest struct {
	Route          string `json:"route"`
	Width          int    `json:"width"`
	TemplateHash   string `json:"template_sha256"`
	SHA            string `json:"sha256"`
	PublicBodyHash string `json:"public_body_sha256,omitempty"`
}

func (d *DB) RecordSEOTemplatePreview(ctx context.Context, shared, intent int64, token string,
	packet SEOTemplateRenderedPreview) (SEOTemplatePreviewProof, error) {
	var proof SEOTemplatePreviewProof
	tx, task, err := d.beginSEOHost(ctx, shared, intent, token, SEOTemplatePreviewStage)
	if err != nil {
		return proof, err
	}
	defer tx.Close()
	run, err := readSEOTemplateImplementationRun(ctx, tx.q, task.site, task.task)
	if err != nil {
		return proof, err
	}
	if _, err := prepareSEOTemplateImplementation(ctx, tx.q, run.SEOTemplateImplementationRequest); err != nil {
		return proof, err
	}
	var revision int
	var approved, target string
	err = tx.q.QueryRowContext(ctx, `SELECT c.revision,c.candidate_sha256,c.record->>'target_manifest_sha256'
FROM seo.template_candidates c JOIN seo.template_code_reviews review USING(site_id,task_id,revision)
WHERE (c.site_id,c.task_id)=($1,$2) AND review.verdict='passed'
ORDER BY c.revision DESC LIMIT 1`, task.site, task.task).Scan(&revision, &approved, &target)
	if err != nil {
		return proof, err
	}
	proof = SEOTemplatePreviewProof{Candidate: approved, Target: target, StaticProof: packet.StaticProof,
		WordPressVersion: packet.WordPressVersion, Checks: packet.Checks, NativeTarget: packet.NativeTarget}
	if packet.Contract != "WordPressThemePreview@1" || packet.Candidate != approved || packet.Target != target ||
		!wordpress.ValidHash(packet.StaticProof) || packet.WordPressVersion == "" || len(packet.WordPressVersion) > 24 ||
		run.Elementor != nil && !wordpress.ValidHash(packet.NativeTarget) || len(packet.Captures) != 2*len(run.Policy.Routes) || len(packet.Checks) > 16 {
		return proof, ErrSEOTaskInput
	}
	checks := []string{"native_template", "content", "navigation", "indexing"}
	if run.Block != nil {
		checks = append(checks, "block_schema")
	} else if run.Elementor != nil {
		checks = append(checks, "elementor_native_schema", "editor_reopen")
	} else {
		checks = append(checks, "php_syntax", "php_display_scope")
	}
	for _, check := range checks {
		if !slices.Contains(packet.Checks, check) {
			return proof, ErrSEOTaskInput
		}
	}
	type slot struct {
		route string
		width int
	}
	seen := map[slot]bool{}
	for _, frame := range packet.Captures {
		key := slot{frame.Route, frame.Width}
		if !slices.Contains(run.Policy.Routes, frame.Route) || seen[key] || frame.Width != 1440 && frame.Width != 412 ||
			!wordpress.ValidHash(frame.TemplateHash) || run.Policy.AutoPublish && !wordpress.ValidHash(frame.PublicBodyHash) || len(frame.Screenshot) == 0 || len(frame.Screenshot) > 1<<20 {
			return proof, ErrSEOTaskInput
		}
		seen[key] = true
		proof.Frames = append(proof.Frames, SEOTemplateFrameDigest{Route: frame.Route, Width: frame.Width, TemplateHash: frame.TemplateHash, PublicBodyHash: frame.PublicBodyHash, SHA: wordpress.Hash(frame.Screenshot)})
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		return proof, err
	}
	// A restarted worker reuses the exact original preview.
	var existing []byte
	err = tx.q.QueryRowContext(ctx, `SELECT record FROM seo.template_preview_results WHERE (site_id,task_id,revision)=($1,$2,$3)`,
		task.site, task.task, revision).Scan(&existing)
	if err == nil {
		if json.Unmarshal(existing, &proof) != nil {
			return proof, ErrSEOTaskInput
		}
		return proof, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return proof, err
	}
	if _, err := tx.q.ExecContext(ctx, `INSERT INTO seo.template_preview_results
(site_id,task_id,revision,stage_id,record) VALUES($1,$2,$3,(SELECT id FROM seo.task_stages WHERE shared_intent_id=$4),$5)`,
		task.site, task.task, revision, intent, raw); err != nil {
		return proof, err
	}
	for i, frame := range packet.Captures {
		if _, err := tx.q.ExecContext(ctx, `INSERT INTO seo.template_preview_frames(site_id,task_id,revision,route,width,sha256,image)
VALUES($1,$2,$3,$4,$5,$6,$7)`, task.site, task.task, revision, frame.Route, frame.Width, proof.Frames[i].SHA, frame.Screenshot); err != nil {
			return proof, err
		}
	}
	return proof, tx.Commit()
}

func (d *DB) SEOTemplatePreview(ctx context.Context, site, task string) (SEOTemplatePreviewProof, bool, error) {
	var proof SEOTemplatePreviewProof
	var raw []byte
	var captured time.Time
	err := d.QueryRowContext(ctx, `SELECT record,created_at FROM seo.template_preview_results
WHERE (site_id,task_id)=($1,$2) ORDER BY revision DESC LIMIT 1`, site, task).Scan(&raw, &captured)
	if errors.Is(err, sql.ErrNoRows) {
		return proof, false, nil
	}
	if err != nil {
		return proof, false, err
	}
	return proof, true, json.Unmarshal(raw, &proof)
}

func (x *SEOBridgeTx) SEOTemplatePreviewImage(task, route string, width int) ([]byte, error) {
	if !wordpress.ValidID(task) || !wordpress.ValidTemplateProbePath(route) || width != 1440 && width != 412 {
		return nil, ErrSEOTaskInput
	}
	var image []byte
	var digest string
	err := x.q.QueryRowContext(x.ctx, `SELECT frame.image,frame.sha256
FROM seo.template_preview_frames frame
WHERE (frame.site_id,frame.task_id,frame.route,frame.width)=($1,$2,$3,$4)
AND frame.revision=(SELECT max(revision) FROM seo.template_preview_results r
 WHERE (r.site_id,r.task_id)=(frame.site_id,frame.task_id))`, x.Site.ID, task, route, width).Scan(&image, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSEOTaskNotFound
	}
	if err == nil && wordpress.Hash(image) != digest {
		return nil, ErrSEOTaskInput
	}
	return image, err
}
