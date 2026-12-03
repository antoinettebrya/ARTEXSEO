package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/Autumn-27/norma/llm"
)

const nativeBlockFixture = "artex-runtime-block//front-page"

func TestWordPressNativeBlockSharedRuntime(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED") != "1" {
		t.Skip("requires native block fixture")
	}
	ctx := t.Context()
	page := "/"
	site := db.SEOSite{ID: wpFixtureSite, Name: "共享区块模板验收", Origin: wpFixtureOrigin, Pages: []string{page}, Language: "zh-cn"}
	original := wpFixtureCLI(t, "eval", "echo file_get_contents(get_theme_root() . '/artex-runtime-block/templates/front-page.html');")
	candidate := strings.Replace(original, "原标题原生区块", "共享流程更新区块", 1)
	if original == candidate {
		t.Fatal("fixture raw template was empty or missing heading")
	}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, page)
	wp := newWPFixture(t)
	wpScope := &wpReleaseFixtureTransport{base: wp.transport.base}
	scope := &nativeRuntimeFixtureTransport{base: wp.transport.base}
	f.s.seoWordPressTransport = scope
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing, Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: wpScope, credential: credential})

	staging := t.TempDir()
	runner := writeNativeRuntimeRunner(t, staging)
	config, err := json.Marshal([]seoMountedTheme{{Site: site.ID, Preview: runner}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(staging, "native-preview-config.json")
	if err = os.WriteFile(path, config, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", path)
	var writer, reviewer, visual atomic.Int32
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, _ *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Template != nil {
					break
				}
			}
			if input.Template == nil || len(input.Template.Run.Files) != 1 || input.Template.Run.Files[0].Text != original || len(input.Template.Run.Native) != 1 || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("native author/reviewer context not frozen through shared worker")
			}
			resolved := input.Template.Run.Native[0]
			block := input.Template.Run.Block
			if block == nil || block.BlockID != nativeBlockFixture || block.Origin != "theme_file" || block.RawHash != wordpress.Hash([]byte(original)) ||
				resolved.Source != nativeBlockFixture || resolved.TemplateHash != block.RawHash {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong native template identity in author/reviewer request")
			}
			var response any
			switch input.Definition.Role {
			case db.SEOContentRole:
				if ref.ProfileID != f.profiles[db.SEOContentRole] {
					return llm.Message{}, "", llm.Usage{}, errors.New("incorrect author profile")
				}
				writer.Add(1)
				response = map[string]any{"changes": []db.SEOTemplateProposedChange{{Path: "template.html", Before: block.RawHash, Text: candidate}}}
			case db.SEOReviewerRole:
				if ref.ProfileID != f.profiles[db.SEOReviewerRole] || input.Template.Candidate == nil ||
					len(input.Template.CandidateFiles) != 1 || input.Template.CandidateFiles[0].Text != candidate {
					return llm.Message{}, "", llm.Usage{}, errors.New("independent reviewer did not receive the exact native candidate")
				}
				reviewer.Add(1)
				response = db.SEOTemplateCodeReview{Candidate: input.Template.Candidate.Hash, Verdict: "passed", Findings: []string{}}
			default:
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected template stage role %s", input.Definition.Role)
			}
			raw, err := json.Marshal(response)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}}, "end_turn", llm.Usage{InputTokens: 300, OutputTokens: 200}, err
		}}, nil
	}
	v := httptest.NewServer(sharedThemeVisualModel(t, f.pg, 2, &visual))
	defer v.Close()
	f.bind(db.SEOVisualQARole, db.LLMProfile{Name: "区块模板视觉审核", Format: "openai", Model: "isolated-template-vision",
		BaseURL: v.URL + "/v1", APIKey: "loopback-fixture", VisionInput: true, MaxTokens: 1800, PriceInputPerM: .01, PriceOutputPerM: .01})
	savePolicy := func(ctx context.Context, change db.SEOTemplateDiscoveryChange) error {
		tx, err := f.pg.BeginSEOBridge(ctx, site.ID, f.owner)
		if err != nil {
			return err
		}
		defer tx.Close()
		owner := db.SEOBridgeMember{ID: f.owner, Role: "site_owner", Revision: 1}
		if _, err := tx.SaveSEOTemplatePolicy(owner, change); err != nil {
			return err
		}
		return tx.Commit()
	}
	policy := db.SEOTemplateDiscoveryChange{
		Settings: db.SEOTemplateDiscoverySettings{Enabled: true, Paths: []string{page}, Batch: 1, IntervalHours: 24,
			Implementation: &db.SEOTemplateImplementationSettings{
				Theme: "artex-runtime-block", Routes: []string{page}, Files: []string{"template.html"}, BlockID: nativeBlockFixture, AutoPublish: true,
			}},
	}
	if err := savePolicy(ctx, policy); err != nil {
		t.Fatal(err)
	}
	disabled := db.SEOTemplateDiscoveryChange{Revision: 1}
	scope.afterCommit = func(ctx context.Context) {
		if err := savePolicy(ctx, disabled); err != nil {
			t.Errorf("could not disable current write policy after real apply: %v", err)
		}
	}
	defer func() {
		if t.Failed() {
			var stages, observations string
			_ = f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(task.state,stage.stage_type,stage.state,stage.output_snapshot) ORDER BY stage.created_at),'[]'::jsonb)
FROM seo.tasks task JOIN seo.task_stages stage ON (task.site_id,task.id)=(stage.site_id,stage.seo_task_id) WHERE task.site_id=$1`, site.ID).Scan(&stages)
			_ = f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(path,status)),'[]'::jsonb) FROM seo.template_source_versions WHERE site_id=$1`, site.ID).Scan(&observations)
			t.Logf("stage state: %.5000s; discovery: %s", stages, observations)
			raw, _ := os.ReadFile(filepath.Join(staging, "native-preview.log"))
			t.Logf("renderer: %.2000s", raw)
		}
	}()
	originalPublic, ok := f.s.captureSEONativeBlockPublic(ctx, site.Origin, page)
	if !ok {
		t.Fatal("could not read the original isolated public block rendering")
	}
	scheduler := newScheduler(f.s)
	scheduler.tick = 150 * time.Millisecond
	scheduleCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); scheduler.Run(scheduleCtx) }()
	defer func() { cancel(); <-done }()
	var taskID string
	waitSEOAcceptanceFor(t, 48*time.Second, "native template scheduler admission", func() bool {
		err := f.pg.QueryRowContext(ctx, `SELECT task_id FROM seo.template_implementation_runs WHERE site_id=$1`, site.ID).Scan(&taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	})
	var task db.SEOSharedTask
	waitSEOAcceptanceFor(t, 65*time.Second, "native template publication", func() bool {
		task = f.status(taskID)
		return task.State == "failed" || task.State == "completed"
	})
	if task.State != "completed" || writer.Load() != 1 || reviewer.Load() != 1 || visual.Load() != 1 {
		t.Fatalf("native workflow: state=%s reason=%s writer=%d reviewer=%d visual=%d", task.State, task.EndReason, writer.Load(), reviewer.Load(), visual.Load())
	}
	proof, exists, err := f.pg.SEOTemplatePreview(ctx, site.ID, taskID)
	if err != nil || !exists || len(proof.Frames) != 2 {
		t.Fatalf("wrong frozen block preview: %+v %v", proof, err)
	}
	var operations, verified, unknown, version int
	var operationID string
	err = f.pg.QueryRowContext(ctx, `SELECT count(DISTINCT r.operation_id),count(*) FILTER(WHERE e.event='verified'),count(*) FILTER(WHERE e.event='delivery_unknown'),
 count(DISTINCT r.operation_id) FILTER(WHERE r.record->>'target_version'=$3),COALESCE(min(r.operation_id::text),'')
 FROM seo.template_native_releases r LEFT JOIN seo.template_native_release_events e USING(site_id,operation_id)
	WHERE (r.site_id,r.task_id)=($1,$2)`, site.ID, taskID, wordpress.Hash([]byte(candidate))).Scan(&operations, &verified, &unknown, &version, &operationID)
	lookedUp := scope.lastLookup.Load()
	if err != nil || operations != 1 || verified != 1 || unknown != 1 || scope.lookups.Load() < 2 || version != 1 || scope.posts.Load() != 1 ||
		scope.dropped.Load() != 1 || lookedUp == nil || *lookedUp != operationID || scope.sources.Load() == 0 {
		t.Fatalf("wrong native deployment count: operations=%d verified=%d unknown=%d target_version=%d POST=%d dropped=%d receipts=%d source=%d: %v",
			operations, verified, unknown, version, scope.posts.Load(), scope.dropped.Load(), scope.lookups.Load(), scope.sources.Load(), err)
	}
	frozenPublic, err := f.pg.SEONativeTemplateOriginalPublic(ctx, site.ID, taskID, operationID)
	if err != nil || frozenPublic[page] != originalPublic {
		t.Fatalf("original public render was not frozen under the persisted apply operation: %+v %v", frozenPublic, err)
	}
	public, err := wordpress.ProbePublicPage(ctx, site.Origin, page, scope)
	if err != nil || public.BodyHash != proof.Frames[0].PublicBodyHash || public.Title == "" {
		t.Fatalf("independent WordPress public probe: %+v %v", public, err)
	}
	actual := wpFixtureCLI(t, "eval", "$native = get_block_template('artex-runtime-block//front-page', 'wp_template'); echo get_post_field('post_content', $native->wp_id, 'raw');")
	if actual != candidate {
		t.Fatal("live WordPress did not return the approved native template bytes")
	}
	t.Logf("isolated native block writes=%d dropped_responses=%d receipt_lookups=%d verified=%d unknown=%d signed_source_reads=%d rendered_frames=%d",
		scope.posts.Load(), scope.dropped.Load(), scope.lookups.Load(), verified, unknown, scope.sources.Load(), len(proof.Frames))
}

type nativeRuntimeFixtureTransport struct {
	base        http.RoundTripper
	posts       atomic.Int32
	sources     atomic.Int32
	dropped     atomic.Int32
	lookups     atomic.Int32
	lastLookup  atomic.Pointer[string]
	afterCommit func(context.Context)
}

func (t *nativeRuntimeFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	const deployments = "/wp-json/artexseo/v3/template-deployments"
	post := r.Method == http.MethodPost && r.URL.Path == deployments
	if post {
		t.posts.Add(1)
	}
	if r.Method == http.MethodGet {
		if r.URL.Path == "/wp-json/artexseo/v3/block-template-source" {
			t.sources.Add(1)
		}
		if id, ok := strings.CutPrefix(r.URL.Path, deployments+"/"); ok {
			t.lastLookup.Store(&id)
			// Force the next attempt through the Scheduler after policy revocation.
			if t.lookups.Add(1) == 1 {
				return nil, context.DeadlineExceeded
			}
		}
	}
	response, err := t.base.RoundTrip(r)
	if post && err == nil && response.StatusCode >= 200 && response.StatusCode < 300 && t.dropped.CompareAndSwap(0, 1) {
		response.Body.Close()
		t.afterCommit(r.Context())
		return nil, context.DeadlineExceeded
	}
	return response, err
}

func writeNativeRuntimeRunner(t *testing.T, staging string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := filepath.Abs("../integrations/wordpress/test/block-template-runtime.cjs")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	lines := []string{"#!/bin/sh", "set -eu"}
	for _, key := range []string{"PATH", "NODE_PATH", "ARTEX_WP_CHROMIUM", "ARTEX_WP_FIXTURE_ADDR", "ARTEX_WP_FIXTURE_RELEASE_CLI", "HOME", "DOCKER_HOST", "DOCKER_CONFIG"} {
		lines = append(lines, "export "+key+"="+quote(os.Getenv(key)))
	}
	lines = append(lines, "exec "+quote(node)+" "+quote(fixture)+" 2>"+quote(filepath.Join(staging, "native-preview.log")))
	path := filepath.Join(staging, "native-preview")
	if err = os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
