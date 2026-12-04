package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/artex/internal/wordpress/templateproof"
	"github.com/Autumn-27/norma/llm"
)

const (
	batchFixturePart      = "artex-runtime-block//batch-header"
	largeBatchFixturePart = "artex-runtime-block//large-batch-header"
	largeBatchWindow      = 180 * time.Minute
)

func TestWordPressTemplateBatchRuntime(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED") != "1" {
		t.Skip("requires isolated WordPress, PostgreSQL and Chromium")
	}
	routes := make([]string, 25)
	for index := range routes {
		routes[index] = fmt.Sprintf("/shared-batch-%02d/", index+1)
	}
	seedTemplateBatchRoutes(t)
	for _, scenario := range []string{"whole_scope", "last_preview_blocked", "later_public_mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			runTemplateBatchFixture(t, routes, scenario)
		})
	}
}

func TestWordPressTemplateLargeBatchRuntime(t *testing.T) {
	if os.Getenv("ARTEX_WP_LARGE_TEMPLATE_CASES") != "1" {
		t.Skip("opt-in large template acceptance")
	}
	if os.Getenv("ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED") != "1" {
		t.Fatal("requires isolated WordPress, PostgreSQL and Chromium")
	}
	for _, test := range []struct {
		name     string
		count    int
		scenario string
	}{
		{"257_whole_scope", 257, "whole_scope"},
		{"257_last_preview_blocked", 257, "last_preview_blocked"},
		{"512_later_public_mismatch", 512, "later_public_mismatch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			routes := make([]string, test.count)
			for index := range routes {
				routes[index] = fmt.Sprintf("/shared-large-%03d/", index+1)
			}
			seedLargeTemplateBatchRoutes(t, test.count)
			runTemplateBatchFixture(t, routes, test.scenario)
		})
	}
}

func seedLargeTemplateBatchRoutes(t *testing.T, count int) {
	t.Helper()
	wpFixtureCLI(t, "eval", fmt.Sprintf(`
$root = get_theme_root() . '/artex-runtime-block';
file_put_contents($root . '/templates/page.html', <<<'BLOCK'
<!-- wp:group {"tagName":"main"} -->
<main class="wp-block-group"><!-- wp:template-part {"slug":"large-batch-header","tagName":"header"} /-->
<!-- wp:post-title {"level":1} /--></main>
<!-- /wp:group -->
BLOCK);
file_put_contents($root . '/parts/large-batch-header.html', <<<'BLOCK'
<!-- wp:paragraph -->
<p>跨批发布共用说明</p>
<!-- /wp:paragraph -->
<!-- wp:paragraph -->
<p>发布前用于核对的正文</p>
<!-- /wp:paragraph -->
BLOCK);
for ($number = 1; $number <= %d; $number++) {
    $slug = sprintf('shared-large-%%03d', $number);
    if (!get_page_by_path($slug)) {
        $page = wp_insert_post(array('post_type'=>'page', 'post_status'=>'publish',
            'post_title'=>sprintf('真实页面 %%03d', $number), 'post_name'=>$slug), true);
        if (is_wp_error($page) || !$page) { WP_CLI::error('Could not seed a large-scope route'); }
    }
}
wp_clean_themes_cache();
`, count))
}

func fixtureTemplateBatchSizes(routeCount int) string {
	var sizes []string
	for first := 0; first < routeCount; first += templateproof.BatchSize {
		sizes = append(sizes, fmt.Sprint(min(templateproof.BatchSize, routeCount-first)))
	}
	return strings.Join(sizes, ",")
}

func seedTemplateBatchRoutes(t *testing.T) {
	t.Helper()
	wpFixtureCLI(t, "eval", `
$root = get_theme_root() . '/artex-runtime-block';
file_put_contents($root . '/templates/page.html', <<<'BLOCK'
<!-- wp:group {"tagName":"main"} -->
<main class="wp-block-group"><!-- wp:template-part {"slug":"batch-header","tagName":"header"} /-->
<!-- wp:post-title {"level":1} /-->
<!-- wp:paragraph -->
<p>属于该页面的固定正文</p>
<!-- /wp:paragraph --></main>
<!-- /wp:group -->
BLOCK);
file_put_contents($root . '/parts/batch-header.html', <<<'BLOCK'
<!-- wp:paragraph -->
<p>跨批发布共用说明</p>
<!-- /wp:paragraph -->
<!-- wp:group {"className":"artex-batch-original"} -->
<div class="wp-block-group artex-batch-original"><!-- wp:paragraph -->
<p>发布前用于核对的正文</p>
<!-- /wp:paragraph --></div>
<!-- /wp:group -->
<!-- wp:group {"className":"artex-batch-remove"} -->
<div class="wp-block-group artex-batch-remove"><!-- wp:paragraph -->
<p>旧布局说明</p>
<!-- /wp:paragraph --></div>
<!-- /wp:group -->
BLOCK);
for ($number = 1; $number <= 25; $number++) {
    $slug = sprintf('shared-batch-%02d', $number);
    if (!get_page_by_path($slug)) {
        $page = wp_insert_post(array('post_type'=>'page', 'post_status'=>'publish', 'post_title'=>'批次真实页面 ' . $number, 'post_name'=>$slug), true);
        if (is_wp_error($page) || !$page) { WP_CLI::error('Could not seed the batch routes'); }
    }
}
wp_clean_themes_cache();
`)
}

func runTemplateBatchFixture(t *testing.T, routes []string, scenario string) {
	t.Helper()
	blockID := batchFixturePart
	impactLimit := len(routes)
	large := impactLimit > templateproof.MaxRoutes
	if large {
		blockID = largeBatchFixturePart
	}
	batchCount := (impactLimit + templateproof.BatchSize - 1) / templateproof.BatchSize
	wpFixtureCLI(t, "eval", fmt.Sprintf(`
$part = get_block_template('%s', 'wp_template_part');
if ($part && $part->wp_id) { wp_delete_post($part->wp_id, true); }
`, blockID))
	ctx := t.Context()
	site := db.SEOSite{ID: wpFixtureSite, Name: "跨批共享模板", Origin: wpFixtureOrigin,
		Pages: append([]string{"/"}, routes[:min(impactLimit, templateproof.MaxCapacityRoutes-1)]...), Language: "zh-cn"}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, routes[0])
	wp := newWPFixture(t)
	scope := &templateBatchFixtureTransport{base: wp.transport.base, lateRoute: routes[len(routes)-1], mismatch: scenario == "later_public_mismatch"}
	f.s.seoWordPressTransport = scope
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{
		transport: &wpReleaseFixtureTransport{base: wp.transport.base}, credential: credential,
	})
	if large {
		// Allow the isolated release credential to cover the entire test window.
		pilot := currentWPReleasePilot()
		pilot.Expires = time.Now().Add(largeBatchWindow + 30*time.Minute)
		raw, err := json.Marshal(pilot)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT_FILE"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	staging := t.TempDir()
	path := filepath.Join(staging, "batch-preview-config.json")
	mount, err := json.Marshal([]seoMountedTheme{{Site: site.ID, Preview: writeNativeRuntimeRunnerScript(t, staging, "template-directory-preview.cjs")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, mount, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", path)

	var writers, reviewers, visuals atomic.Int32
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, _ *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, message := range req.Messages {
				if message.Role == llm.RoleUser && json.Unmarshal([]byte(message.Text()), &input) == nil && input.Template != nil {
					break
				}
			}
			template := input.Template
			if template == nil || template.Run.Block == nil || template.Run.Block.BlockID != blockID ||
				template.Run.Impact != nil || template.ImpactSummary == nil || template.ImpactSummary.RouteCount != len(routes) ||
				!wordpress.ValidHash(template.ImpactSummary.Digest) || !slices.Equal(template.Run.Policy.Routes, routes[:templateproof.BatchSize]) ||
				len(template.Run.Evidence) != templateproof.BatchSize || len(template.Run.Files) != 1 || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("missing bounded model projection of the full impact manifest")
			}
			source := template.Run.Files[0].Text
			updated := source
			if !large {
				updated = strings.ReplaceAll(source, "artex-batch-original", "artex-batch-candidate")
				if index := strings.Index(updated, `<!-- wp:group {"className":"artex-batch-remove"} -->`); index >= 0 {
					updated = strings.TrimRight(updated[:index], "\n")
				}
			}
			text := "已批准的跨批正文"
			if scenario == "last_preview_blocked" {
				text = "跨批预览拒绝夹具"
			}
			updated = strings.Replace(updated, "发布前用于核对的正文", text, 1)
			var response any
			switch input.Definition.Role {
			case db.SEOContentRole:
				if ref.ProfileID != f.profiles[db.SEOContentRole] || source == updated {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected writer or unchanged shared part")
				}
				writers.Add(1)
				response = map[string]any{"changes": []db.SEOTemplateProposedChange{
					{Path: "template.html", Before: template.Run.Block.RawHash, Text: updated},
				}}
			case db.SEOReviewerRole:
				if ref.ProfileID != f.profiles[db.SEOReviewerRole] || template.Candidate == nil ||
					len(template.CandidateFiles) != 1 || template.CandidateFiles[0].Text != updated {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong candidate for independent code review")
				}
				reviewers.Add(1)
				response = db.SEOTemplateCodeReview{Candidate: template.Candidate.Hash, Verdict: "passed", Findings: []string{}}
			default:
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected role %s", input.Definition.Role)
			}
			raw, err := json.Marshal(response)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
				"end_turn", llm.Usage{InputTokens: 300, OutputTokens: 200}, err
		}}, nil
	}
	var visualMu sync.Mutex
	var visualBatches [][]string
	visual := httptest.NewServer(sharedThemeVisualFixture(t, f.pg, 0, &visuals, func(labels []string) {
		visualMu.Lock()
		defer visualMu.Unlock()
		visualBatches = append(visualBatches, labels)
	}))
	defer visual.Close()
	f.bind(db.SEOVisualQARole, db.LLMProfile{Name: "跨批独立视觉审核", Format: "openai", Model: "isolated-template-vision",
		BaseURL: visual.URL + "/v1", APIKey: "isolated-batch-fixture", VisionInput: true, MaxTokens: 1800,
		PriceInputPerM: .01, PriceOutputPerM: .01})
	directoryPolicy := map[string]any{
		"adapters": []string{"block_theme"}, "object_types": []string{"wp_template_part"},
		"themes": []string{"artex-runtime-block"}, "capabilities": []string{"block_markup"}, "auto_implement": true,
		"auto_publish": true, "review_hours": 24, "max_per_hour": 1, "failure_backoff_minutes": 30, "max_repairs": 0,
	}
	if large {
		directoryPolicy["max_impact_routes"] = impactLimit
		directoryPolicy["batch_window_minutes"] = int(largeBatchWindow / time.Minute)
	}
	f.call(http.MethodPut, "/api/seo/v1/sites/"+site.ID+"/template-sources/policy", map[string]any{
		"expected_revision": 0, "settings": map[string]any{"enabled": true, "include_assets": false, "routes": routes, "batch_size": 12, "interval_hours": 24,
			"directory_operations": directoryPolicy,
		},
	}, "", http.StatusOK)

	defer logTemplateBatchFixture(t, f, staging)
	start := func(runtime *Server, parent context.Context) func() {
		scheduler := newScheduler(runtime)
		scheduler.tick = 150 * time.Millisecond
		run, cancel := context.WithCancel(parent)
		done := make(chan struct{})
		go func() { defer close(done); scheduler.Run(run) }()
		return func() { cancel(); <-done }
	}
	stop := start(f.s, ctx)
	defer func() { stop() }()
	var taskID string
	requireLive := func() {
		t.Helper()
		var reason string
		err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(max(shared.end_reason),'')
FROM seo.template_implementation_runs run JOIN seo.tasks task ON (task.site_id,task.id)=(run.site_id,run.task_id)
JOIN public.tasks shared ON shared.id=task.shared_task_id
WHERE shared.status IN ('failed','timeout') AND ($1='' OR task.id=$1)`, taskID).Scan(&reason)
		expectedRejection := scenario == "last_preview_blocked" && taskID != "" && reason == "template_preview_failed"
		if err != nil || reason != "" && !expectedRejection {
			t.Fatalf("shared template workflow terminated early: %s %v", reason, err)
		}
	}
	firstBatchTimeout := 3 * time.Minute
	if large {
		firstBatchTimeout = 15 * time.Minute
	}
	waitSEOAcceptanceFor(t, firstBatchTimeout, "the first persistent template preview batch", func() bool {
		if f.pg.QueryRowContext(ctx, `SELECT task_id FROM seo.template_preview_batches WHERE batch_number=1`).Scan(&taskID) == nil {
			return true
		}
		requireLive()
		return false
	})
	if scenario == "whole_scope" {
		if !large {
			waitSEOAcceptanceFor(t, 5*time.Second, "the second preview intent to wait durably", func() bool {
				var waiting bool
				err := f.pg.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.task_stages stage
JOIN seo.host_stage_retries retry ON retry.stage_id=stage.id WHERE stage.seo_task_id=$1
AND stage.stage_type='template_preview' AND stage.current_attempt AND stage.state='waiting')`, taskID).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return waiting
			})
		}
		stop()
		if large {
			// A completed @2 batch hands off immediately. Drain the original
			// Engine before reloading, even if it has claimed the next batch.
			wait, cancelWait := context.WithTimeout(ctx, 10*time.Second)
			err := f.s.engine.Wait(wait)
			cancelWait()
			if err != nil {
				t.Fatal(err)
			}
		}
		if scope.posts.Load() != 0 {
			t.Fatal("shared object deployed before runtime restart and full coverage")
		}
		var task db.SEOSharedTask
		route := fmt.Sprintf("/api/seo/v1/sites/%s/tasks/%s", site.ID, taskID)
		if err := json.Unmarshal(f.call(http.MethodGet, route, nil, "", http.StatusOK), &task); err != nil ||
			task.Workflow == nil || task.Workflow.TemplateBatches == nil {
			t.Fatalf("task API omitted the persistent batch view: %v", err)
		}
		progress := task.Workflow.TemplateBatches
		if progress.RouteCount != impactLimit || progress.Total != batchCount || progress.Coverage != "complete" || progress.Unresolved != 0 ||
			!wordpress.ValidHash(progress.DirectoryVersion) || !slices.ContainsFunc(progress.Phases, func(phase db.SEOTemplateBatchPhaseView) bool {
			waiting := phase.State == "waiting" && phase.NextAt != nil
			return phase.Phase == "preview" && phase.Completed == 1 && (waiting || large && phase.State == "running")
		}) {
			t.Fatalf("task API progress does not reflect the archived batch and next attempt: %+v", progress)
		}
		reloadCtx, cancelReload := context.WithCancel(ctx)
		reloaded := reloadSEOAcceptanceRuntime(t, reloadCtx, f.s)
		defer func() {
			cancelReload()
			wait, cancelWait := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelWait()
			if err := reloaded.engine.Wait(wait); err != nil {
				t.Error(err)
			}
		}()
		reloaded.restoreTaskRuntimes()
		stop = start(reloaded, reloadCtx)
	}
	timeout := 7 * time.Minute
	if scenario == "later_public_mismatch" {
		// Allow the scheduled 60s and 180s rechecks plus all three
		// restore readbacks on the slower GitHub Chromium runner.
		timeout = 10 * time.Minute
	}
	if large {
		timeout = largeBatchWindow
	}
	waitSEOAcceptanceFor(t, timeout, scenario+" final state", func() bool {
		var complete bool
		var query string
		switch scenario {
		case "whole_scope":
			query = `SELECT EXISTS(SELECT 1 FROM seo.template_dispatches WHERE task_id=$1 AND action='apply' AND state='verified')`
		case "last_preview_blocked":
			query = `SELECT EXISTS(SELECT 1 FROM seo.task_stages WHERE seo_task_id=$1 AND current_attempt AND state='failed'
AND output_snapshot->>'error'='template_preview_failed')`
		case "later_public_mismatch":
			query = `SELECT count(*)=2 FROM seo.template_dispatches WHERE task_id=$1 AND state='restored'`
		}
		if err := f.pg.QueryRowContext(ctx, query, taskID).Scan(&complete); err != nil {
			t.Fatal(err)
		}
		if !complete {
			requireLive()
		}
		return complete
	})
	assertTemplateBatchFixture(t, f, scope, taskID, scenario, routes)
	if writers.Load() != 1 || reviewers.Load() != 1 {
		t.Fatalf("expected one writer and independent code review, got %d and %d", writers.Load(), reviewers.Load())
	}
	visualMu.Lock()
	defer visualMu.Unlock()
	if scenario == "last_preview_blocked" {
		if len(visualBatches) != 0 {
			t.Fatalf("visual review started for a blocked preview: %v", visualBatches)
		}
		return
	}
	if len(visualBatches) != batchCount || int(visuals.Load()) != batchCount {
		t.Fatalf("expected %d independent visual requests, got %d", batchCount, visuals.Load())
	}
	for index, labels := range visualBatches {
		first := index * templateproof.BatchSize
		last := min(first+templateproof.BatchSize, len(routes))
		var want []string
		for _, route := range routes[first:last] {
			want = append(want, route+" · 1440 px", route+" · 412 px")
		}
		if !slices.Equal(slices.Sorted(slices.Values(labels)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("visual request %d covered %v, want %v", index+1, labels, want)
		}
	}
}

func logTemplateBatchFixture(t *testing.T, f *seoImageWorkflowTest, staging string) {
	if !t.Failed() {
		return
	}
	var states string
	if err := f.pg.QueryRowContext(t.Context(), `SELECT COALESCE(jsonb_agg(jsonb_build_array(task.state,stage.stage_type,stage.state,
stage.output_snapshot->>'error') ORDER BY stage.created_at),'[]'::jsonb)::text
FROM seo.tasks task JOIN seo.task_stages stage ON (task.site_id,task.id)=(stage.site_id,stage.seo_task_id)`).Scan(&states); err == nil {
		t.Logf("template batch stages %s", states)
	}
	if raw, err := os.ReadFile(filepath.Join(staging, "native-preview.log")); err == nil {
		t.Logf("isolated Chromium runner %s", raw[max(0, len(raw)-3000):])
	}
}

func assertTemplateBatchFixture(t *testing.T, f *seoImageWorkflowTest,
	scope *templateBatchFixtureTransport, taskID, scenario string, routes []string) {
	t.Helper()
	ctx := t.Context()
	routeCount := len(routes)
	large := routeCount > templateproof.MaxRoutes
	blockID := batchFixturePart
	if large {
		blockID = largeBatchFixturePart
	}
	fullSizes := fixtureTemplateBatchSizes(routeCount)
	beforeLast := ((routeCount - 1) / templateproof.BatchSize) * templateproof.BatchSize
	beforeLastSizes := fixtureTemplateBatchSizes(beforeLast)
	lastBatch := beforeLast/templateproof.BatchSize + 1
	var impactRaw []byte
	if err := f.pg.QueryRowContext(ctx, `SELECT record->'impact' FROM seo.template_implementation_runs WHERE task_id=$1`, taskID).Scan(&impactRaw); err != nil {
		t.Fatal(err)
	}
	var manifest db.SEOTemplateImpactManifest
	if err := json.Unmarshal(impactRaw, &manifest); err != nil || !manifest.Valid() ||
		!slices.EqualFunc(manifest.Routes, routes, func(relation db.SEOTemplateImpactRoute, path string) bool { return relation.Path == path }) {
		t.Fatalf("full frozen impact differs from the %d published fixture routes: %v", routeCount, err)
	}
	var previewSizes string
	if err := f.pg.QueryRowContext(ctx, `SELECT string_agg(jsonb_array_length(record->'routes')::text,',' ORDER BY batch_number)
FROM seo.template_preview_batches WHERE task_id=$1`, taskID).Scan(&previewSizes); err != nil {
		t.Fatal(err)
	}
	if scenario == "last_preview_blocked" {
		var dispatches, frames int
		err := f.pg.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM seo.template_dispatches WHERE task_id=$1),
(SELECT count(*) FROM seo.template_preview_batch_frames WHERE task_id=$1)`, taskID).Scan(&dispatches, &frames)
		if err != nil || dispatches != 0 || scope.posts.Load() != 0 || previewSizes != beforeLastSizes || frames != beforeLast*2 {
			t.Fatalf("last failed preview applied or rewrote an earlier batch: dispatches=%d posts=%d previews=%s frames=%d err=%v",
				dispatches, scope.posts.Load(), previewSizes, frames, err)
		}
		t.Logf("isolated coverage: routes=%d archived_preview_batches=%d/%d dual_viewport_frames=%d bridge_apply=0 bridge_restore=0",
			routeCount, lastBatch-1, lastBatch, frames)
		return
	}
	if previewSizes != fullSizes {
		t.Fatalf("preview coverage %s instead of %s", previewSizes, fullSizes)
	}
	preview, exists, err := f.pg.SEOTemplatePreview(ctx, f.site.ID, taskID)
	originalComputedCount := 2 * routeCount
	if large {
		originalComputedCount = 0
	}
	if err != nil || !exists || len(preview.Frames) != 2*routeCount ||
		len(preview.OriginalComputed) != originalComputedCount || len(preview.OriginalPublic) != routeCount {
		t.Fatalf("missing aggregate browser evidence: %v frames=%d originals=%d paths=%d", err,
			len(preview.Frames), len(preview.OriginalComputed), len(preview.OriginalPublic))
	}
	if !large {
		var notApplicable, absent bool
		var originalPadding, updatedPadding int
		for _, frame := range preview.Frames {
			for _, alignment := range frame.StyleRequirements {
				notApplicable = notApplicable || (frame.Route == "/shared-batch-13/" && alignment.Status == "not_applicable")
				absent = absent || (frame.Route == "/shared-batch-25/" && alignment.Status == "required_absent" &&
					strings.HasSuffix(alignment.Selector, ".artex-batch-remove"))
			}
			if frame.Route == "/shared-batch-25/" && slices.ContainsFunc(frame.ComputedStyles, func(style wordpress.TemplateComputedStyle) bool {
				return style.Selector == "div.artex-batch-candidate" && style.Property == "padding" && style.Value == "23px"
			}) {
				updatedPadding++
			}
		}
		for _, frame := range preview.OriginalComputed {
			if frame.Route == "/shared-batch-25/" && slices.Contains(frame.ComputedStyles, wordpress.TemplateComputedStyle{
				Selector: "div.artex-batch-original", Property: "padding", Value: "11px",
			}) && slices.Contains(frame.ComputedStyles, wordpress.TemplateComputedStyle{
				Selector: "div.artex-batch-candidate", Property: "padding", Missing: true,
			}) {
				originalPadding++
			}
		}
		if !notApplicable || !absent || originalPadding != 2 || updatedPadding != 2 {
			t.Fatalf("unexpected per-route applicability or computed evidence: n/a=%v removed=%v original=%d updated=%d",
				notApplicable, absent, originalPadding, updatedPadding)
		}
	} else {
		var frames, distinctHashes, aggregateFrames int
		err := f.pg.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT sha256),
(SELECT count(*) FROM seo.template_preview_frames WHERE task_id=$1)
FROM seo.template_preview_batch_frames WHERE task_id=$1`, taskID).Scan(&frames, &distinctHashes, &aggregateFrames)
		if err != nil || frames != 2*routeCount || distinctHashes != frames || aggregateFrames != 0 {
			t.Fatalf("expected distinct screenshots archived only by batch: frames=%d distinct=%d aggregate=%d err=%v",
				frames, distinctHashes, aggregateFrames, err)
		}
	}
	var applies int
	var evidenceRaw []byte
	if err := f.pg.QueryRowContext(ctx, `SELECT count(*), (array_agg(record->'evidence'))[1]
FROM seo.template_native_releases WHERE task_id=$1 AND action='apply'`, taskID).Scan(&applies, &evidenceRaw); err != nil {
		t.Fatal(err)
	}
	var evidence wordpress.TemplateDeploymentEvidence
	if err := json.Unmarshal(evidenceRaw, &evidence); err != nil || applies != 1 || !slices.Equal(evidence.AffectedRoutes, routes) ||
		!evidence.BatchEvidence.Valid(routes, manifest.Digest) || evidence.BatchEvidence.Candidate != preview.Candidate ||
		len(evidence.Preview) != 2*len(routes) {
		t.Fatalf("signed operation missing frozen complete range: operations=%d err=%v", applies, err)
	}
	if large && (evidence.BatchEvidence.Contract != templateproof.LargeContract || evidence.BatchEvidence.RouteLimit != routeCount) {
		t.Fatalf("signed operation missing the frozen large-scope contract: %+v", evidence.BatchEvidence)
	}
	checkReadback := func(action, expectedSizes string) {
		t.Helper()
		var sizes string
		var operations int
		err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(string_agg(cardinality(routes)::text,',' ORDER BY batch_number),''), count(DISTINCT operation_id)
FROM seo.template_readback_batches WHERE task_id=$1 AND action=$2 AND result='verified'`, taskID, action).Scan(&sizes, &operations)
		if err != nil || sizes != expectedSizes || operations != 1 {
			t.Fatalf("%s readback proof %s on %d operations, expected %s: %v", action, sizes, operations, expectedSizes, err)
		}
	}
	actual := wpFixtureCLI(t, "eval", fmt.Sprintf(`
$part = get_block_template('%s', 'wp_template_part');
echo $part->wp_id ? get_post_field('post_content', $part->wp_id, 'raw') : $part->content;
`, blockID))
	if scenario == "whole_scope" {
		checkReadback("apply", fullSizes)
		styled := large || (strings.Contains(actual, "artex-batch-candidate") && !strings.Contains(actual, "artex-batch-remove"))
		if scope.posts.Load() != 1 || !strings.Contains(actual, "已批准的跨批正文") || !styled {
			t.Fatalf("expected one real deploy of the shared part: sends=%d", scope.posts.Load())
		}
		t.Logf("isolated coverage: routes=%d preview_batches=%d dual_viewport_frames=%d bridge_apply=1 bridge_restore=0 apply_readback_routes=%d runtime_resumed=true",
			routeCount, lastBatch, len(preview.Frames), routeCount)
		return
	}
	checkReadback("apply", beforeLastSizes)
	checkReadback("restore", fullSizes)
	var mismatches int
	if err := f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.template_readback_batches
WHERE task_id=$1 AND action='apply' AND result='mismatch' AND batch_number=$2 AND failed_route=$3`,
		taskID, lastBatch, routes[routeCount-1]).Scan(&mismatches); err != nil {
		t.Fatal(err)
	}
	styled := large || (strings.Contains(actual, "artex-batch-original") && strings.Contains(actual, "artex-batch-remove") &&
		!strings.Contains(actual, "artex-batch-candidate"))
	if scope.posts.Load() != 2 || scope.dropped.Load() != 2 || scope.lookups.Load() < 2 || scope.stale.Load() < 3 || mismatches < 3 ||
		!strings.Contains(actual, "发布前用于核对的正文") || strings.Contains(actual, "已批准的跨批正文") || !styled {
		t.Fatalf("conditioned restore not reconciled: sends=%d dropped=%d receipt lookups=%d cached=%d mismatches=%d",
			scope.posts.Load(), scope.dropped.Load(), scope.lookups.Load(), scope.stale.Load(), mismatches)
	}
	t.Logf("isolated coverage: routes=%d preview_batches=%d dual_viewport_frames=%d bridge_apply=1 bridge_restore=1 apply_readback_routes=%d restore_readback_routes=%d confirmed_mismatches=%d lost_responses=%d original_receipt_lookups=%d",
		routeCount, lastBatch, len(preview.Frames), beforeLast, routeCount, mismatches, scope.dropped.Load(), scope.lookups.Load())
}

type templateBatchFixtureTransport struct {
	base      http.RoundTripper
	lateRoute string
	mismatch  bool
	before    atomic.Pointer[[]byte]
	posts     atomic.Int32
	dropped   atomic.Int32
	lookups   atomic.Int32
	stale     atomic.Int32
}

func (transport *templateBatchFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	const deployments = "/wp-json/artexseo/v3/template-deployments"
	post := r.Method == http.MethodPost && r.URL.Path == deployments
	if post {
		transport.posts.Add(1)
	}
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, deployments+"/") {
		transport.lookups.Add(1)
	}
	response, err := transport.base.RoundTrip(r)
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 || !transport.mismatch {
		return response, err
	}
	if post {
		response.Body.Close()
		transport.dropped.Add(1)
		return nil, context.DeadlineExceeded
	}
	if r.Method != http.MethodGet || r.URL.Path != transport.lateRoute || r.URL.RawQuery != "" {
		return response, nil
	}
	switch transport.posts.Load() {
	case 0:
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return nil, err
		}
		transport.before.Store(&body)
		response.Body = io.NopCloser(bytes.NewReader(body))
	case 1:
		if body := transport.before.Load(); body != nil {
			transport.stale.Add(1)
			response.Body.Close()
			response.Header.Del("Content-Length")
			response.ContentLength = int64(len(*body))
			response.Body = io.NopCloser(bytes.NewReader(*body))
		}
	}
	return response, nil
}
