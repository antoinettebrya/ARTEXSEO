package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

const SEOTemplatePreviewStage = "template_preview"

type SEOTemplateRenderCapture struct {
	Route             string                              `json:"route"`
	Width             int                                 `json:"width"`
	TemplateHash      string                              `json:"template_sha256"`
	Screenshot        []byte                              `json:"screenshot"`
	PublicBodyHash    string                              `json:"public_body_sha256,omitempty"`
	PublicHTML        string                              `json:"public_html,omitempty"`
	Stylesheets       []wordpress.TemplateStylesheetProof `json:"stylesheets,omitempty"`
	ComputedStyles    []wordpress.TemplateComputedStyle   `json:"computed_styles,omitempty"`
	StyleRequirements []SEOTemplateStyleRequirement       `json:"-"`
}

type SEOTemplateRenderedPreview struct {
	Contract         string                                         `json:"contract_version"`
	Candidate        string                                         `json:"candidate_sha256"`
	Target           string                                         `json:"target_manifest_sha256"`
	WordPressVersion string                                         `json:"wordpress_version"`
	StaticProof      string                                         `json:"static_validation_sha256"`
	Checks           []string                                       `json:"checks"`
	Captures         []SEOTemplateRenderCapture                     `json:"captures"`
	Failures         []SEOTemplatePreviewFailure                    `json:"failures,omitempty"`
	NativeTarget     string                                         `json:"native_target_sha256,omitempty"`
	ImpactManifest   string                                         `json:"impact_manifest_sha256,omitempty"`
	StyleBaseline    []SEOTemplateFrameDigest                       `json:"-"`
	BatchNumber      int                                            `json:"-"`
	BatchStarted     time.Time                                      `json:"-"`
	OriginalPublic   map[string]SEONativeTemplatePublicProof        `json:"-"`
	OriginalComputed []SEOTemplateFrameDigest                       `json:"-"`
	OriginalStyles   map[string][]wordpress.TemplateStylesheetProof `json:"-"`
}

type SEOTemplatePreviewFailure struct {
	Route  string `json:"route,omitempty"`
	Check  string `json:"check"`
	Detail string `json:"detail"`
}

type SEOTemplatePreviewProof struct {
	Candidate        string                                         `json:"candidate_sha256"`
	Target           string                                         `json:"target_manifest_sha256"`
	WordPressVersion string                                         `json:"wordpress_version"`
	StaticProof      string                                         `json:"static_validation_sha256"`
	Checks           []string                                       `json:"checks"`
	Frames           []SEOTemplateFrameDigest                       `json:"frames"`
	NativeTarget     string                                         `json:"native_target_sha256,omitempty"`
	StyleProbes      []wordpress.TemplateComputedStyle              `json:"style_probes,omitempty"`
	ImpactManifest   string                                         `json:"impact_manifest_sha256,omitempty"`
	OriginalPublic   map[string]SEONativeTemplatePublicProof        `json:"original_public,omitempty"`
	OriginalComputed []SEOTemplateFrameDigest                       `json:"original_computed,omitempty"`
	OriginalStyles   map[string][]wordpress.TemplateStylesheetProof `json:"original_styles,omitempty"`
}

type SEOTemplateFrameDigest struct {
	Route             string                              `json:"route"`
	Width             int                                 `json:"width"`
	TemplateHash      string                              `json:"template_sha256"`
	SHA               string                              `json:"sha256"`
	PublicBodyHash    string                              `json:"public_body_sha256,omitempty"`
	PublicRenderHash  string                              `json:"public_render_sha256,omitempty"`
	Stylesheets       []wordpress.TemplateStylesheetProof `json:"stylesheets,omitempty"`
	ComputedStyles    []wordpress.TemplateComputedStyle   `json:"computed_styles,omitempty"`
	StyleRequirements []SEOTemplateStyleRequirement       `json:"style_requirements,omitempty"`
}

func (run SEOTemplateImplementationRun) StyleProbes(changes []themeartifact.Change) ([]wordpress.TemplateComputedStyle, error) {
	var result []wordpress.TemplateComputedStyle
	for _, change := range changes {
		if run.Elementor != nil {
			var edits wordpress.ElementorEdits
			if change.Path != "document.json" || json.Unmarshal(change.Data, &edits) != nil {
				return nil, ErrSEOTaskInput
			}
			return wordpress.ElementorStyleProbes(run.Elementor.ObjectID, edits)
		}
		var before string
		if run.Block != nil && change.Path == "template.html" {
			before = run.Block.Value
		} else {
			index := slices.IndexFunc(run.Files, func(file SEOTemplateSourceFile) bool { return file.Path == change.Path })
			if index < 0 {
				return nil, ErrSEOTaskInput
			}
			before = run.Files[index].Text
		}
		switch {
		case strings.HasSuffix(change.Path, ".php"), strings.HasSuffix(change.Path, ".html"), strings.HasSuffix(change.Path, ".css"):
			extract := wordpress.TemplateStyleProbes
			if run.ImpactDigest() != "" {
				extract = wordpress.TemplateRouteStyleProbes
			}
			probes, err := extract(before, string(change.Data), strings.HasSuffix(change.Path, ".css"))
			if err != nil {
				return nil, err
			}
			result = append(result, probes...)
		}
	}
	return wordpress.MergeTemplateStyleProbes(result)
}

func (proof SEOTemplatePreviewProof) RequiredStylesObserved(styles []wordpress.TemplateComputedStyle) bool {
	for _, probe := range proof.StyleProbes {
		if !slices.ContainsFunc(styles, func(style wordpress.TemplateComputedStyle) bool {
			return style.Selector == probe.Selector && style.Property == probe.Property && style.Missing == probe.Missing &&
				(probe.Value == "" || style.Value == probe.Value) && style.Valid()
		}) {
			return false
		}
	}
	return true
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
	var changeRaw []byte
	err = tx.q.QueryRowContext(ctx, `SELECT c.revision,c.candidate_sha256,c.record->>'target_manifest_sha256',c.record->'changes'
FROM seo.template_candidates c JOIN seo.template_code_reviews review USING(site_id,task_id,revision)
WHERE (c.site_id,c.task_id)=($1,$2) AND review.verdict='passed'
ORDER BY c.revision DESC LIMIT 1`, task.site, task.task).Scan(&revision, &approved, &target, &changeRaw)
	if err != nil {
		return proof, err
	}
	routes := run.Policy.Routes
	if run.UsesBatchedEvidence() {
		batches := run.RouteBatches()
		if packet.BatchNumber < 1 || packet.BatchNumber > len(batches) {
			return proof, ErrSEOTaskInput
		}
		routes = batches[packet.BatchNumber-1]
	} else if packet.BatchNumber != 0 {
		return proof, ErrSEOTaskInput
	}
	proof = SEOTemplatePreviewProof{Candidate: approved, Target: target, StaticProof: packet.StaticProof,
		WordPressVersion: packet.WordPressVersion, Checks: packet.Checks, NativeTarget: packet.NativeTarget, ImpactManifest: packet.ImpactManifest}
	if packet.Contract != "WordPressThemePreview@1" || packet.Candidate != approved || packet.Target != target ||
		packet.ImpactManifest != run.ImpactDigest() ||
		!wordpress.ValidHash(packet.StaticProof) || packet.WordPressVersion == "" || len(packet.WordPressVersion) > 24 ||
		run.Elementor != nil && !wordpress.ValidHash(packet.NativeTarget) || len(packet.Captures) != 2*len(routes) || len(packet.Checks) > 16 {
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
	var changes []themeartifact.Change
	if err := json.Unmarshal(changeRaw, &changes); err != nil {
		return proof, err
	}
	proof.StyleProbes, err = run.StyleProbes(changes)
	if err != nil {
		return proof, ErrSEOTaskInput
	}
	if proof.ImpactManifest != "" {
		if err := packet.ResolveRouteStyles(proof.StyleProbes); err != nil {
			return proof, err
		}
	}
	requiredStyles := make(map[string]string)
	for _, change := range changes {
		if strings.HasSuffix(change.Path, ".css") {
			requiredStyles[change.Path] = change.After
		}
	}
	matchedStyles := make(map[string]bool)
	type slot struct {
		route string
		width int
	}
	seen := map[slot]bool{}
	for _, frame := range packet.Captures {
		key := slot{frame.Route, frame.Width}
		if !slices.Contains(routes, frame.Route) || seen[key] || frame.Width != 1440 && frame.Width != 412 ||
			!wordpress.ValidHash(frame.TemplateHash) || len(frame.Screenshot) == 0 || len(frame.Screenshot) > 1<<20 {
			return proof, ErrSEOTaskInput
		}
		renderHash, bodyHash := wordpress.TemplateRenderDigests(frame.PublicHTML, tx.Site.Origin, frame.Route)
		digest := SEOTemplateFrameDigest{Route: frame.Route, Width: frame.Width,
			TemplateHash: frame.TemplateHash, PublicRenderHash: renderHash,
			Stylesheets: frame.Stylesheets, ComputedStyles: frame.ComputedStyles, SHA: wordpress.Hash(frame.Screenshot),
			StyleRequirements: frame.StyleRequirements}
		if run.Policy.AutoPublish && !wordpress.ValidHash(renderHash) || len(frame.Stylesheets) > 16 ||
			len(frame.ComputedStyles) > wordpress.MaxTemplateStyleProbes || len(frame.Stylesheets) != 0 && len(frame.ComputedStyles) == 0 ||
			!proof.RequiredFrameStylesObserved(digest) ||
			!wordpress.MatchTemplateStyleClasses(frame.PublicHTML, frame.ComputedStyles) ||
			bodyHash != "" && frame.PublicBodyHash != "" && frame.PublicBodyHash != bodyHash {
			return proof, ErrSEOTaskInput
		}
		if bodyHash == "" {
			bodyHash = frame.PublicBodyHash
		}
		properties := make(map[[2]string]bool, len(frame.ComputedStyles))
		for _, style := range frame.ComputedStyles {
			property := [2]string{style.Selector, style.Property}
			if !style.Valid() || properties[property] {
				return proof, ErrSEOTaskInput
			}
			properties[property] = true
		}
		assets := make(map[string]bool, len(frame.Stylesheets))
		for _, stylesheet := range frame.Stylesheets {
			if !stylesheet.Valid() || assets[stylesheet.Path] || requiredStyles[stylesheet.Path] != stylesheet.Hash {
				return proof, ErrSEOTaskInput
			}
			assets[stylesheet.Path] = true
			matchedStyles[stylesheet.Path] = true
		}
		seen[key] = true
		digest.PublicBodyHash = bodyHash
		proof.Frames = append(proof.Frames, digest)
	}
	if !run.UsesBatchedEvidence() && len(requiredStyles) != len(matchedStyles) {
		return proof, ErrSEOTaskInput
	}
	for _, wide := range proof.Frames {
		if wide.Width != 1440 {
			continue
		}
		for _, narrow := range proof.Frames {
			if narrow.Route == wide.Route && narrow.Width == 412 &&
				!slices.Equal(wide.Stylesheets, narrow.Stylesheets) {
				return proof, ErrSEOTaskInput
			}
		}
	}
	if run.UsesBatchedEvidence() {
		proof.OriginalPublic, proof.OriginalComputed, proof.OriginalStyles = packet.OriginalPublic, packet.OriginalComputed, packet.OriginalStyles
		return recordSEOTemplatePreviewBatch(tx, task, intent, run, revision, routes, packet, proof, requiredStyles)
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
		if json.Unmarshal(existing, &proof) != nil || proof.Candidate != approved || proof.ImpactManifest != run.ImpactDigest() {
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

func (d *DB) SEOTemplatePreviewIdentity(ctx context.Context, site, task string) (candidate, impact string, err error) {
	err = d.QueryRowContext(ctx, `SELECT record->>'candidate_sha256',COALESCE(record->>'impact_manifest_sha256','')
FROM seo.template_preview_results WHERE (site_id,task_id)=($1,$2) ORDER BY revision DESC LIMIT 1`, site, task).Scan(&candidate, &impact)
	return candidate, impact, err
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
		err = x.q.QueryRowContext(x.ctx, `SELECT frame.image,frame.sha256
FROM seo.template_preview_batch_frames frame
JOIN seo.template_preview_results result USING(site_id,task_id,revision)
WHERE (frame.site_id,frame.task_id,frame.route,frame.width)=($1,$2,$3,$4)
AND frame.revision=(SELECT max(revision) FROM seo.template_preview_results r
 WHERE (r.site_id,r.task_id)=(frame.site_id,frame.task_id))`, x.Site.ID, task, route, width).Scan(&image, &digest)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSEOTaskNotFound
	}
	if err == nil && wordpress.Hash(image) != digest {
		return nil, ErrSEOTaskInput
	}
	return image, err
}
