package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
)

type seoTemplatePreviewRequest struct {
	Contract       string                            `json:"contract_version"`
	Site           string                            `json:"site_id"`
	Task           string                            `json:"task_id"`
	Theme          string                            `json:"stylesheet"`
	Source         string                            `json:"source_manifest_sha256"`
	Target         string                            `json:"target_manifest_sha256"`
	Candidate      string                            `json:"candidate_sha256"`
	Generation     string                            `json:"candidate_directory"`
	Routes         []string                          `json:"routes"`
	Changes        []themeartifact.File              `json:"changed_files"`
	Block          *wordpress.BlockTemplateSource    `json:"native_block,omitempty"`
	NativePatch    string                            `json:"native_patch,omitempty"`
	Elementor      *wordpress.ElementorDocument      `json:"native_elementor,omitempty"`
	Attachments    []int64                           `json:"approved_attachment_ids,omitempty"`
	StyleProbes    []wordpress.TemplateComputedStyle `json:"style_probes,omitempty"`
	ImpactManifest string                            `json:"impact_manifest_sha256,omitempty"`
}

func executeSEOTemplatePreview(ctx context.Context, executable string, request seoTemplatePreviewRequest) (db.SEOTemplateRenderedPreview, error) {
	var result db.SEOTemplateRenderedPreview
	if !filepath.IsAbs(executable) || len(request.Routes) == 0 || len(request.Routes) > templateproof.BatchSize {
		return result, db.ErrSEOTaskInput
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return result, err
	}
	// The executable is installed by the operator to run in their configured
	// isolated renderer. No program name, path, argument or environment entry
	// comes from proposed PHP or model output.
	cmd := exec.CommandContext(ctx, executable)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.Stdin = bytes.NewReader(raw)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return result, err
	}
	if err := cmd.Start(); err != nil {
		return result, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(out, 16<<20+1))
	if readErr != nil || len(raw) > 16<<20 {
		_ = cmd.Process.Kill()
	}
	runErr := cmd.Wait()
	if readErr != nil || len(raw) > 16<<20 {
		return result, errors.New("isolated theme preview failed")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(json.RawMessage)) != io.EOF ||
		result.Candidate != request.Candidate || result.Target != request.Target || result.ImpactManifest != request.ImpactManifest {
		return db.SEOTemplateRenderedPreview{}, db.ErrSEOTaskInput
	}
	if len(result.Captures) > len(request.Routes)*2 || len(result.Failures) == 0 && len(result.Captures) != len(request.Routes)*2 ||
		runErr != nil && len(result.Failures) == 0 || len(result.Failures) > templateproof.BatchSize {
		return db.SEOTemplateRenderedPreview{}, db.ErrSEOTaskInput
	}
	for _, finding := range result.Failures {
		if finding.Route != "" && !slices.Contains(request.Routes, finding.Route) ||
			!slices.Contains([]string{"php_syntax", "php_display_scope", "block_schema", "elementor_native_schema", "editor_reopen", "native_template", "content", "navigation", "indexing", "render"}, finding.Check) ||
			strings.TrimSpace(finding.Detail) == "" || len(finding.Detail) > 700 || strings.ContainsFunc(finding.Detail, unicode.IsControl) {
			return db.SEOTemplateRenderedPreview{}, db.ErrSEOTaskInput
		}
	}
	return result, nil
}

func (s *Server) runSEOTemplatePreview(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
	prepared, err := s.m.pg.ReviewedSEOTemplateCandidate(ctx, stage.SiteID, stage.TaskID)
	if errors.Is(err, db.ErrSEOReleaseAuthority) {
		return db.SEOWorkflowOutput{Error: "template_scope_changed"}, nil
	}
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	proof, exists, err := s.m.pg.SEOTemplatePreview(ctx, stage.SiteID, stage.TaskID)
	if err != nil {
		return db.SEOWorkflowOutput{}, err
	}
	if !exists || proof.Candidate != prepared.Candidate.Hash || proof.ImpactManifest != prepared.Run.ImpactDigest() {
		config := seoMountedThemes()[stage.SiteID]
		if config.Preview == "" {
			return db.SEOWorkflowOutput{Error: "isolated_template_renderer_unavailable"}, nil
		}
		run, candidate := prepared.Run, prepared.Candidate
		batch, routes, err := s.m.pg.NextSEOTemplatePreviewBatch(ctx, stage, prepared)
		if errors.Is(err, db.ErrSEOTemplateBatchExpired) {
			return db.SEOWorkflowOutput{Error: err.Error()}, nil
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		started := time.Now()
		request := seoTemplatePreviewRequest{Contract: "WordPressThemePreview@1", Site: stage.SiteID, Task: stage.TaskID,
			Theme: run.Policy.Theme, Source: run.SourceHash, Target: candidate.TargetHash, Candidate: candidate.Hash,
			Routes: routes, ImpactManifest: run.ImpactDigest()}
		request.StyleProbes, err = run.StyleProbes(candidate.Changes)
		if err != nil {
			return db.SEOWorkflowOutput{Error: "template_preview_evidence_unverified"}, nil
		}
		var original db.SEOTemplateRenderedPreview
		if batch > 0 {
			original, err = s.captureSEOTemplateBatchOriginal(ctx, run, request.StyleProbes, routes, candidate.Changes)
		} else {
			original.StyleBaseline, err = s.captureSEOTemplateStyleBaseline(ctx, run, request.StyleProbes)
		}
		if errors.Is(err, db.ErrSEOTemplateStyleRelationship) {
			return db.SEOWorkflowOutput{Error: db.ErrSEOTemplateStyleRelationship.Error()}, nil
		}
		if err != nil {
			if batch > 0 && errors.Is(err, wordpress.ErrRemote) {
				return db.SEOWorkflowOutput{Error: "template_original_public_unverified", Retry: true}, nil
			}
			if errors.Is(err, db.ErrSEOReleaseAuthority) {
				return db.SEOWorkflowOutput{Error: "template_scope_changed"}, nil
			}
			return db.SEOWorkflowOutput{}, err
		}
		if run.Elementor != nil {
			if len(candidate.Changes) != 1 || candidate.Changes[0].Path != "document.json" {
				return db.SEOWorkflowOutput{Error: "template_native_patch_unverified"}, nil
			}
			var edits wordpress.ElementorEdits
			if json.Unmarshal(candidate.Changes[0].Data, &edits) != nil ||
				!run.Elementor.AllowsEdits(edits, run.Policy.ElementorAttachments) {
				return db.SEOWorkflowOutput{Error: "template_native_patch_unverified"}, nil
			}
			request.Elementor, request.NativePatch, request.Attachments = run.Elementor,
				string(candidate.Changes[0].Data), run.Policy.ElementorAttachments
		} else if run.Block != nil {
			if len(candidate.Changes) != 1 || candidate.Changes[0].Path != "template.html" {
				return db.SEOWorkflowOutput{Error: "template_native_patch_unverified"}, nil
			}
			request.Block, request.NativePatch = run.Block, string(candidate.Changes[0].Data)
		} else {
			store := themeartifact.Store{Root: config.Root, Policy: themeartifact.Policy{
				Site: stage.SiteID, Theme: run.Policy.Theme, Revision: run.PolicyRevision, Routes: run.Policy.Routes, Files: run.Policy.Files,
			}}
			preparePreview := store.PreparePreview
			if len(run.Workers) != 0 {
				preparePreview = store.PreparePreviewFromVersion
			}
			generation, err := preparePreview(run.SourceHash, candidate.TargetHash, candidate.Changes)
			if errors.Is(err, themeartifact.ErrConflict) {
				return db.SEOWorkflowOutput{Error: "template_source_changed"}, nil
			}
			if err != nil {
				return db.SEOWorkflowOutput{Error: "template_preview_generation_failed"}, nil
			}
			request.Generation = generation.Directory
		}
		hashes := map[string]bool{}
		for _, source := range run.SourceManifest {
			hashes[source.Hash] = true
		}
		for _, object := range candidate.Changes {
			request.Changes = append(request.Changes, themeartifact.File{Path: object.Path, Hash: object.After})
			hashes[object.After] = true
		}
		packet, err := executeSEOTemplatePreview(ctx, config.Preview, request)
		if err != nil {
			return db.SEOWorkflowOutput{Error: "template_preview_failed"}, nil
		}
		if len(packet.Failures) > 0 {
			out, err := json.Marshal(map[string]any{"failures": packet.Failures})
			return db.SEOWorkflowOutput{Result: out, Error: "template_preview_failed"}, err
		}
		packet.StyleBaseline = original.StyleBaseline
		if run.Elementor != nil && wordpress.ValidHash(packet.NativeTarget) {
			hashes[packet.NativeTarget] = true
		}
		for i := range packet.Captures {
			if err := ctx.Err(); err != nil {
				return db.SEOWorkflowOutput{}, err
			}
			frame := &packet.Captures[i]
			asset, err := seoimage.Sanitize(frame.Screenshot)
			if err != nil || asset.Width != frame.Width || !hashes[frame.TemplateHash] || !wordpress.ValidHash(asset.SHA256) {
				return db.SEOWorkflowOutput{Error: "template_preview_frame_unverified"}, nil
			}
			frame.Screenshot = asset.Data
		}
		if batch > 0 {
			packet.BatchNumber, packet.BatchStarted = batch, started
			packet.OriginalPublic, packet.OriginalComputed, packet.OriginalStyles = original.OriginalPublic, original.OriginalComputed, original.OriginalStyles
		}
		proof, err = s.m.pg.RecordSEOTemplatePreview(ctx, stage.SharedTaskID, stage.Intent, token, packet)
		if errors.Is(err, db.ErrSEOTemplateStyleRelationship) || errors.Is(err, db.ErrSEOTemplateBatchExpired) {
			return db.SEOWorkflowOutput{Error: err.Error()}, nil
		}
		if errors.Is(err, db.ErrSEOTaskInput) || errors.Is(err, db.ErrSEOReleaseAuthority) {
			return db.SEOWorkflowOutput{Error: "template_preview_evidence_unverified"}, nil
		}
		if err != nil {
			return db.SEOWorkflowOutput{}, err
		}
		if batch > 0 && proof.Candidate == "" {
			return db.SEOWorkflowOutput{Error: db.SEOTemplateBatchPending, Retry: true,
				Result: seoTemplateBatchProgress("preview", batch, len(run.RouteBatches()))}, nil
		}
	}
	if len(proof.OriginalPublic) > 0 {
		return db.SEOWorkflowOutput{Result: seoTemplateBatchProgress("preview", len(prepared.Run.RouteBatches()), len(prepared.Run.RouteBatches()))}, nil
	}
	raw, err := json.Marshal(map[string]any{"status": "template_preview_verified", "site_id": stage.SiteID,
		"task_id": stage.TaskID, "template_preview": proof})
	return db.SEOWorkflowOutput{Result: raw}, err
}

func seoTemplateBatchProgress(phase string, completed, total int) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{"phase": phase, "completed_batches": completed, "total_batches": total})
	return raw
}

func (s *Server) getSEOTemplatePreviewImage(w http.ResponseWriter, r *http.Request) {
	width, err := strconv.Atoi(r.PathValue("width"))
	if err != nil {
		writeSEOTaskError(w, db.ErrSEOTaskInput)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	image, err := tx.SEOTemplatePreviewImage(r.PathValue("task"), r.URL.Query().Get("route"), width)
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(image)
}
