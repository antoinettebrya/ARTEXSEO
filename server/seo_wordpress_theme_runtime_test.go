package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/Autumn-27/norma/llm"
)

func assertSharedWordPressTemplateRuntime(t *testing.T, staging, driver, socket string, policy themeartifact.Policy, original map[string][]byte, fault *themeFixtureDispatchFault, remoteNodes int) (string, string) {
	t.Helper()
	ctx := t.Context()
	site := db.SEOSite{ID: wpFixtureSite, Name: "共享主题验收", Origin: wpFixtureOrigin,
		Pages: policy.Routes, Language: "zh-cn"}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, "/artex-theme-article/")
	wp := newWPFixture(t)
	staleCSS := &themeStaleCSSFixture{base: wp.transport.base, css: string(original["style.css"])}
	scope := &wpReleaseFixtureTransport{base: staleCSS}
	f.s.seoWordPressTransport = scope
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: scope, credential: credential})
	runtime := "runtime"
	if remoteNodes > 0 {
		runtime = fmt.Sprintf("runtime-remote-%d", remoteNodes)
	}
	storeRoot := filepath.Join(staging, runtime)
	sourceRoot := filepath.Join(staging, runtime+"-source")
	if err := os.MkdirAll(storeRoot, 0755); err != nil {
		t.Fatal(err)
	}
	for name, body := range original {
		path := filepath.Join(sourceRoot, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0644); err != nil {
			t.Fatal(err)
		}
	}
	store := themeartifact.Store{Root: storeRoot, Policy: policy}
	if err := store.Initialize(sourceRoot); err != nil {
		t.Fatal(err)
	}
	runner := writeSharedThemePreviewRunner(t, staging, driver, storeRoot)
	config := seoMountedTheme{Site: site.ID, Root: storeRoot, Preview: runner}
	var replica *isolatedClusterPeer
	if remoteNodes > 0 {
		port := 9443
		if remoteNodes == 1 {
			port = 9444
		}
		config.RemoteWorkers, replica = sharedThemeRemoteWorkers(t, staging, sourceRoot, driver, policy, port, remoteNodes > 1)
		if replica != nil {
			staleCSS.applied = func() bool { return replica.sends.Load() > 0 }
		}
	} else {
		config.Socket, config.KeyFile = socket, filepath.Join(staging, "key")
		staleCSS.applied = func() bool { return fault.applies.Load() > 0 }
	}
	configData, err := json.Marshal([]seoMountedTheme{config})
	if err != nil {
		t.Fatal(err)
	}
	mount := filepath.Join(staging, "runtime-config.json")
	if err := os.WriteFile(mount, configData, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", mount)
	var writer, review, visual atomic.Int32
	originalCode := string(original["index.php"])
	nextCode := strings.Replace(originalCode, "已审核主题模板", "共享流程已发布", 1)
	if originalCode == nextCode {
		t.Fatal("the fixture did not supply a meaningful native template change")
	}
	themeCSS := string(original["style.css"])
	nextCSS := strings.Replace(themeCSS, "#d9ebef", "#afc3d6", 1)
	if themeCSS == nextCSS {
		t.Fatal("the fixture did not supply a meaningful CSS change")
	}
	f.s.engine.seoPlanProvider = sharedThemeTextModel(t, f, originalCode, nextCode, themeCSS, nextCSS, &writer, &review)
	v := httptest.NewServer(sharedThemeVisualModel(t, f.pg, 4, &visual))
	defer v.Close()
	f.bind(db.SEOVisualQARole, db.LLMProfile{Name: "共享模板视觉审核", Format: "openai", Model: "isolated-template-vision",
		BaseURL: v.URL + "/v1", APIKey: "loopback-fixture", VisionInput: true, MaxTokens: 1800,
		PriceInputPerM: .01, PriceOutputPerM: .01})
	tx, err := f.pg.BeginSEOBridge(ctx, site.ID, f.owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	_, err = tx.SaveSEOTemplatePolicy(db.SEOBridgeMember{ID: f.owner, Role: "site_owner", Revision: 1}, db.SEOTemplateDiscoveryChange{
		Settings: db.SEOTemplateDiscoverySettings{Enabled: true, Paths: policy.Routes, Batch: 2, IntervalHours: 24,
			Implementation: &db.SEOTemplateImplementationSettings{Theme: policy.Theme, Routes: policy.Routes, Files: []string{"index.php", "style.css"}, AutoPublish: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			var stages []byte
			if err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(task.state,stage.stage_type,
 stage.state,stage.output_snapshot->>'error') ORDER BY stage.created_at),'[]'::jsonb)
FROM seo.tasks task JOIN seo.task_stages stage ON (task.site_id,task.id)=(stage.site_id,stage.seo_task_id) WHERE task.site_id=$1`, site.ID).
				Scan(&stages); err == nil {
				t.Logf("shared theme stage states: %s", stages)
			}
			var routes []byte
			if err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(route,status,reason)),'[]'::jsonb)
FROM seo.template_source_versions WHERE site_id=$1`, site.ID).Scan(&routes); err == nil {
				t.Logf("native template source states: %s", routes)
			}
			if raw, err := os.ReadFile(filepath.Join(staging, "runtime-preview.log")); err == nil && len(raw) != 0 {
				t.Logf("isolated renderer output: %s", raw[:min(len(raw), 4000)])
			}
		}
	}()
	scheduler := newScheduler(f.s)
	scheduler.tick = 150 * time.Millisecond
	scheduleCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); scheduler.Run(scheduleCtx) }()
	defer func() { cancel(); <-done }()
	var taskID string
	waitSEOAcceptanceFor(t, 65*time.Second, "automatic template workflow admission", func() bool {
		err := f.pg.QueryRowContext(ctx, `SELECT task_id FROM seo.template_implementation_runs WHERE site_id=$1`, site.ID).Scan(&taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	})
	var task db.SEOSharedTask
	waitSEOAcceptanceFor(t, 85*time.Second, "template workflow publication", func() bool {
		task = f.status(taskID)
		return task.State == "failed" || task.State == "completed"
	})
	if task.State != "completed" || writer.Load() != 1 || review.Load() != 1 || visual.Load() != 1 {
		t.Fatalf("runtime did not complete the template workflow: state=%s reason=%s writer=%d reviewer=%d visual=%d",
			task.State, task.EndReason, writer.Load(), review.Load(), visual.Load())
	}
	proof, exists, err := f.pg.SEOTemplatePreview(ctx, site.ID, taskID)
	if err != nil || !exists || len(proof.Frames) != 4 {
		t.Fatalf("missing frozen preview audit: %+v %v", proof, err)
	}
	public := themeArtifactScreens(t, "active", "共享流程已发布", "rgb(175, 195, 214)")
	assertThemeTemplate(t, public, []byte(nextCode))
	var releases, verified, pending int
	wantPending := 1
	if remoteNodes == 1 {
		wantPending = 0
	}
	if err := f.pg.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM seo.template_file_releases WHERE (site_id,task_id)=($1,$2)),
(SELECT count(*) FROM seo.template_file_release_events WHERE (site_id,task_id)=($1,$2) AND event='verified'),
(SELECT count(*) FROM seo.template_file_release_events WHERE (site_id,task_id)=($1,$2) AND event='readback_pending')`, site.ID, taskID).
		Scan(&releases, &verified, &pending); err != nil ||
		releases != 1 || verified != 1 || pending != wantPending || staleCSS.served.Load() != (wantPending > 0) {
		t.Fatalf("expected one verified file operation after stale CSS cache: releases=%d verified=%d pending=%d stale=%v err=%v",
			releases, verified, pending, staleCSS.served.Load(), err)
	}
	var operation, payload, state string
	var attempts int
	err = f.pg.QueryRowContext(ctx, `SELECT d.operation_id,r.record->>'payload_sha256',d.state,d.attempts
FROM seo.template_dispatches d JOIN seo.template_file_releases r USING(site_id,task_id,operation_id)
WHERE (d.site_id,d.task_id,d.action)=($1,$2,'apply')`, site.ID, taskID).Scan(&operation, &payload, &state, &attempts)
	if err != nil || state != "verified" {
		t.Fatalf("public readback failed to verify the original operation: state=%s err=%v", state, err)
	}
	if remoteNodes > 1 {
		nodes, err := f.pg.SEOTemplateWorkerViews(ctx, site.ID, taskID)
		if err != nil || len(nodes) != 2 || attempts != 2 || replica.sends.Load() != 2 ||
			nodes[0].Scope.Worker != "replica-worker" || nodes[0].State != "applied" || nodes[0].ApplyAttempts != 2 ||
			nodes[1].Scope.Worker != "wordpress-node" || nodes[1].State != "applied" || nodes[1].ApplyAttempts != 1 ||
			nodes[0].CurrentVersion != proof.Target || nodes[1].CurrentVersion != proof.Target {
			t.Fatalf("two-node runtime did not verify one deployment after replica outage: attempts=%d replica_requests=%d nodes=%+v err=%v",
				attempts, replica.sends.Load(), nodes, err)
		}
		t.Logf("isolated multi-node Classic runtime: operation=%s replica_requests=%d wordpress_node_writes=%d verified=%d",
			operation, replica.sends.Load(), nodes[1].ApplyAttempts, verified)
	} else if remoteNodes == 1 {
		nodes, err := f.pg.SEOTemplateWorkerViews(ctx, site.ID, taskID)
		client, _, clientErr := newSEOThemeWorker(config, policy, config.RemoteWorkers[0].Scope)
		if err != nil || clientErr != nil || len(nodes) != 0 || attempts != 1 {
			t.Fatalf("single-remote compatibility: attempts=%d nodes=%+v err=%v client=%v", attempts, nodes, err, clientErr)
		}
		info, err := client.Info(ctx)
		if err != nil || info.CurrentVersion != proof.Target || info.Scope != config.RemoteWorkers[0].Scope {
			t.Fatalf("real single-remote Worker did not reach the approved generation: %+v %v", info, err)
		}
	} else {
		interrupted := fault.interruption.Load()
		if interrupted == nil || *interrupted != operation || attempts != 1 || fault.applies.Load() != 1 || fault.statusRequests.Load() < 2 {
			t.Fatalf("pre-send restart did not reconcile the original reservation: state=%s attempts=%d apply=%d status=%d",
				state, attempts, fault.applies.Load(), fault.statusRequests.Load())
		}
		t.Logf("isolated classic template: reserved=%s apply=%d status=%d css_pending=%d verified=%d",
			operation, fault.applies.Load(), fault.statusRequests.Load(), pending, verified)
	}
	return operation, payload
}

type themeStaleCSSFixture struct {
	base    http.RoundTripper
	css     string
	applied func() bool
	served  atomic.Bool
}

func (f *themeStaleCSSFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := f.base.RoundTrip(r)
	if err == nil && response.StatusCode == http.StatusOK && r.URL.Path == "/wp-content/themes/artex-managed/style.css" &&
		f.applied != nil && f.applied() && f.served.CompareAndSwap(false, true) {
		response.Body.Close()
		response.Body = io.NopCloser(strings.NewReader(f.css))
		response.ContentLength = int64(len(f.css))
	}
	return response, err
}

func sharedThemeTextModel(t *testing.T, f *seoImageWorkflowTest, source, candidate, sourceCSS, candidateCSS string, writer, reviewer *atomic.Int32) seoPlanProvider {
	t.Helper()
	return func(ref db.SEOProfileRef, _ *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Template != nil {
					break
				}
			}
			if input.Template == nil || len(input.Template.Run.Files) != 2 || input.Template.Run.Files[0].Text != source ||
				input.Template.Run.Files[1].Path != "style.css" || input.Template.Run.Files[1].Text != sourceCSS ||
				len(input.Template.Run.Native) != 2 || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, errors.New("expected exact archived template bytes and two native routes")
			}
			var response any
			switch input.Definition.Role {
			case db.SEOContentRole:
				if ref.ProfileID != f.profiles[db.SEOContentRole] {
					return llm.Message{}, "", llm.Usage{}, errors.New("incorrect implementation profile")
				}
				writer.Add(1)
				response = map[string]any{"changes": []db.SEOTemplateProposedChange{
					{Path: "index.php", Before: themeartifact.Digest([]byte(source)), Text: candidate},
					{Path: "style.css", Before: themeartifact.Digest([]byte(sourceCSS)), Text: candidateCSS},
				}}
			case db.SEOReviewerRole:
				if ref.ProfileID != f.profiles[db.SEOReviewerRole] || input.Template.Candidate == nil ||
					len(input.Template.CandidateFiles) != 2 || input.Template.CandidateFiles[0].Text != candidate ||
					input.Template.CandidateFiles[1].Path != "style.css" || input.Template.CandidateFiles[1].Text != candidateCSS {
					return llm.Message{}, "", llm.Usage{}, errors.New("independent code review did not receive the exact candidate")
				}
				reviewer.Add(1)
				response = db.SEOTemplateCodeReview{Candidate: input.Template.Candidate.Hash, Verdict: "passed", Findings: []string{}}
			default:
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected renderer stage %s", input.Definition.Role)
			}
			raw, err := json.Marshal(response)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
				"end_turn", llm.Usage{InputTokens: 300, OutputTokens: 200}, err
		}}, nil
	}
}

func sharedThemeVisualModel(t *testing.T, pg *db.DB, frames int, calls *atomic.Int32) http.HandlerFunc {
	return sharedThemeVisualFixture(t, pg, frames, calls, nil)
}

func sharedThemeVisualFixture(t *testing.T, pg *db.DB, frames int, calls *atomic.Int32, reviewed func([]string)) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string `json:"model"`
			Messages []struct {
				Content []struct {
					Text     string `json:"text"`
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"content"`
			} `json:"messages"`
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&request) != nil ||
			request.Model != "isolated-template-vision" || len(request.Messages) != 1 || len(request.Messages[0].Content) < 3 {
			t.Errorf("the isolated visual model did not receive labelled frames")
			http.Error(w, "visual request", http.StatusBadRequest)
			return
		}
		blocks := request.Messages[0].Content
		var candidate, task string
		var revision int
		if err := pg.QueryRowContext(r.Context(), `SELECT candidate_sha256,task_id,revision
FROM seo.template_candidates WHERE site_id=$1 ORDER BY created_at DESC LIMIT 1`, wpFixtureSite).
			Scan(&candidate, &task, &revision); err != nil || !strings.Contains(blocks[0].Text, candidate) {
			t.Errorf("visual request candidate proof: %v", err)
			http.Error(w, "candidate", http.StatusBadRequest)
			return
		}
		type archivedFrame struct {
			width int
			hash  string
		}
		expected := make(map[string]archivedFrame)
		rows, err := pg.QueryContext(r.Context(), `SELECT route,width,sha256 FROM seo.template_preview_frames
WHERE (site_id,task_id,revision)=($1,$2,$3)
UNION ALL
SELECT frame.route,frame.width,frame.sha256 FROM seo.template_preview_batch_frames frame
JOIN seo.template_implementation_runs run USING(site_id,task_id)
WHERE (frame.site_id,frame.task_id,frame.revision)=($1,$2,$3)
  AND run.record->>'batch_contract'=$4`, wpFixtureSite, task, revision, templateproof.LargeContract)
		if err != nil {
			t.Errorf("visual request frame archive: %v", err)
			http.Error(w, "frame", http.StatusBadRequest)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var route string
			var frame archivedFrame
			if err := rows.Scan(&route, &frame.width, &frame.hash); err != nil {
				t.Errorf("visual request frame archive: %v", err)
				http.Error(w, "frame", http.StatusBadRequest)
				return
			}
			expected[fmt.Sprintf("%s · %d px", route, frame.width)] = frame
		}
		requestedFrames := (len(blocks) - 1) / 2
		if err := rows.Err(); err != nil || len(blocks)%2 != 1 ||
			reviewed == nil && (frames != 0 && frames != len(expected) || requestedFrames != len(expected)) ||
			reviewed != nil && (requestedFrames < 2 || requestedFrames > 24) {
			t.Errorf("visual request frame count: archived=%d requested=%d err=%v", len(expected), len(blocks)/2, err)
			http.Error(w, "frame", http.StatusBadRequest)
			return
		}
		labels := make([]string, 0, requestedFrames)
		for i := 1; i < len(blocks); i += 2 {
			encoded, ok := strings.CutPrefix(blocks[i+1].ImageURL.URL, "data:image/webp;base64,")
			raw, err := base64.StdEncoding.DecodeString(encoded)
			cfg, _, imgErr := image.DecodeConfig(bytes.NewReader(raw))
			label, prefix := strings.CutPrefix(blocks[i].Text, fmt.Sprintf("截图 %d（", (i+1)/2))
			label, suffix := strings.CutSuffix(label, "）")
			frame, found := expected[label]
			if !ok || err != nil || imgErr != nil || !prefix || !suffix || !found ||
				cfg.Width != frame.width || wordpress.Hash(raw) != frame.hash {
				t.Errorf("visual request mislabeled or substituted a sanitized frame: label=%s width=%d err=%v image=%v", label, cfg.Width, err, imgErr)
				http.Error(w, "frame", http.StatusBadRequest)
				return
			}
			labels = append(labels, label)
			delete(expected, label)
		}
		calls.Add(1)
		if reviewed != nil {
			reviewed(labels)
		}
		verdict, _ := json.Marshal(map[string]string{"status": "passed", "reason": "桌面与移动预览均清晰", "candidate_sha256": candidate})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(verdict)}}},
			"usage":   map[string]int{"prompt_tokens": 800, "completion_tokens": 45},
		})
	}
}

func writeSharedThemePreviewRunner(t *testing.T, staging, driver, store string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	env := []string{"NODE_PATH", "ARTEX_WP_CHROMIUM", "ARTEX_WP_FIXTURE_ADDR", "ARTEX_WP_FIXTURE_CLASSIC_ROUTES", "HOME", "DOCKER_HOST", "DOCKER_CONFIG"}
	lines := []string{"#!/bin/sh", "set -eu"}
	for _, key := range env {
		lines = append(lines, "export "+key+"="+quote(os.Getenv(key)))
	}
	fixture, err := filepath.Abs("../integrations/wordpress/test")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{node, filepath.Join(fixture, "theme-artifact-preview-runner.cjs"), staging, store, driver,
		os.Getenv("ARTEX_WP_FIXTURE_ARTIFACT_LINT"), filepath.Join(fixture, "theme-artifact-browser.cjs")}
	for i, arg := range args {
		args[i] = quote(arg)
	}
	lines = append(lines, "exec "+strings.Join(args, " ")+" 2>"+quote(filepath.Join(staging, "runtime-preview.log")))
	wrapper := filepath.Join(staging, "runtime-preview")
	if err := os.WriteFile(wrapper, []byte(strings.Join(lines, "\n")+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}
