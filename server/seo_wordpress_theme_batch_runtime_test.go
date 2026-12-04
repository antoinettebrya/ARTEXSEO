package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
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
	"github.com/Autumn-27/artex/internal/wordpress/themeartifact"
	"github.com/Autumn-27/norma/llm"
)

const classicBatchLabel = "已审核主题模板"

func runClassicBatchRuntimeArtifactFixture(t *testing.T, root, driver string) {
	t.Helper()
	routes := []string{"/", "/artex-theme-article/"}
	for number := 1; number <= 23; number++ {
		routes = append(routes, fmt.Sprintf("/classic-impact-%02d/", number))
	}
	original := writeThemeArtifactFixture(t, filepath.Join(root, "original"), classicBatchLabel, true, false)
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	policy := themeartifact.Policy{Site: wpFixtureSite, Theme: "artex-managed", Revision: 1,
		Routes: routes, Files: []string{"index.php", "style.css"}}
	config, err := json.Marshal(map[string]any{
		"root": "/artex-theme-store/active", "socket": "/run/artex-fixture/worker.sock",
		"key_file": "/run/artex-fixture/key", "policy": policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "worker.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "key"), []byte(hex.EncodeToString(key)), 0600); err != nil {
		t.Fatal(err)
	}
	themeArtifactDriver(t, driver, "initialize")
	socket := filepath.Join(root, "batch.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	fault := &themeFixtureDispatchFault{}
	fault.armed.Store(true)
	fault.dropRestore.Store(true)
	worker := &http.Server{Handler: themeArtifactFixtureRelay(t, driver, fault), ReadHeaderTimeout: 5 * time.Second}
	go worker.Serve(listener)
	defer worker.Close()
	priorTheme := wpFixtureCLI(t, "option", "get", "stylesheet")
	defer wpFixtureCLI(t, "theme", "activate", priorTheme)
	wpFixtureCLI(t, "theme", "activate", "artex-managed")
	wpFixtureCLI(t, "eval", `
$entry = wp_insert_post(array('post_type'=>'page','post_status'=>'publish',
    'post_title'=>'原站专题文章','post_name'=>'artex-theme-article'), true);
if (is_wp_error($entry) || !$entry) { WP_CLI::error('Could not seed the Classic article'); }
for ($number = 1; $number <= 23; $number++) {
    $page = wp_insert_post(array('post_type'=>'page','post_status'=>'publish',
        'post_title'=>sprintf('Classic 路由 %02d',$number),'post_name'=>sprintf('classic-impact-%02d',$number)), true);
    if (is_wp_error($page) || !$page) { WP_CLI::error('Could not seed a Classic batch route'); }
}
update_option('artexseo_fixture_classic_fault_path','/classic-impact-23/',false);
`)
	fixture := newWPFixture(t)
	if status, source := themeArtifactPublic(t, fixture, "/"); status != http.StatusOK || source != themeartifact.Digest(original["index.php"]) {
		t.Fatalf("packaged Classic worker did not provide a readable initial generation: status=%d source=%s", status, source)
	}
	t.Run("SharedRuntimeLargeImpactUnixSocket", func(t *testing.T) {
		runClassicBatchTemplateRuntime(t, root, driver, socket, policy, original, fault, false)
		themeArtifactDriver(t, driver, "permissions")
		if status, source := themeArtifactPublic(t, fixture, "/"); status != http.StatusOK || source != themeartifact.Digest(original["index.php"]) {
			t.Fatalf("native PHP could not read the restored signed generation: status=%d source=%s", status, source)
		}
	})
	t.Run("SharedRuntimeLargeImpactRemoteNodes", func(t *testing.T) {
		runClassicBatchTemplateRuntime(t, root, driver, "", policy, original, nil, true)
		themeArtifactDriver(t, driver, "permissions")
	})
	t.Run("SharedRuntimeSingleRemoteWorker", func(t *testing.T) {
		single := policy
		single.Routes = routes[:2]
		assertSharedWordPressTemplateRuntime(t, root, driver, "", single, original, nil, 1)
	})
}

func runClassicBatchTemplateRuntime(t *testing.T, staging, driver, socket string,
	policy themeartifact.Policy, original map[string][]byte, fault *themeFixtureDispatchFault, remote bool) {
	t.Helper()
	ctx := t.Context()
	routes := policy.Routes
	scopeJSON, err := json.Marshal(routes)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_WP_FIXTURE_CLASSIC_ROUTES", string(scopeJSON))
	site := db.SEOSite{ID: wpFixtureSite, Name: "Classic 跨批共享主题", Origin: wpFixtureOrigin, Pages: routes, Language: "zh-cn"}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, "/artex-theme-article/")
	wp := newWPFixture(t)
	public := &classicBatchPublicTransport{base: wp.transport.base, lateRoute: routes[len(routes)-1]}
	f.s.seoWordPressTransport = public
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{
		transport: &wpReleaseFixtureTransport{base: wp.transport.base}, credential: credential,
		pilotLifetime: 35 * time.Minute,
	})
	execution := t.TempDir()
	sourceDir := filepath.Join(execution, "source")
	storeDir := filepath.Join(execution, "store")
	if err := os.MkdirAll(storeDir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, body := range original {
		target := filepath.Join(sourceDir, name)
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, body, 0644); err != nil {
			t.Fatal(err)
		}
	}
	store := themeartifact.Store{Root: storeDir, Policy: policy}
	if err := store.Initialize(sourceDir); err != nil {
		t.Fatal(err)
	}
	config := seoMountedTheme{Site: site.ID, Root: storeDir, Preview: writeSharedThemePreviewRunner(t, staging, driver, storeDir)}
	var replica *isolatedClusterPeer
	if remote {
		config.RemoteWorkers, replica = sharedThemeRemoteWorkers(t, staging, sourceDir, driver, policy, 9443, true)
		replica.failNextApply.Store(false)
		replica.dropRestore.Store(true)
	} else {
		config.Socket, config.KeyFile = socket, filepath.Join(staging, "key")
	}
	mount, err := json.Marshal([]seoMountedTheme{config})
	if err != nil {
		t.Fatal(err)
	}
	mountPath := filepath.Join(execution, "classic-batch-mount.json")
	if err := os.WriteFile(mountPath, mount, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", mountPath)
	originalCSS := string(original["style.css"])
	nextCSS := strings.Replace(originalCSS, "#d9ebef", "#afc3d6", 1)
	if nextCSS == originalCSS {
		t.Fatal("Classic fixture has no visible CSS change")
	}
	var writers, reviewers, visuals atomic.Int32
	f.s.engine.seoPlanProvider = classicBatchTextFixture(f, routes, originalCSS, nextCSS, &writers, &reviewers)
	var reviewedMu sync.Mutex
	var reviewed [][]string
	visual := httptest.NewServer(sharedThemeVisualFixture(t, f.pg, 0, &visuals, func(labels []string) {
		reviewedMu.Lock()
		defer reviewedMu.Unlock()
		reviewed = append(reviewed, labels)
	}))
	defer visual.Close()
	f.bind(db.SEOVisualQARole, db.LLMProfile{Name: "Classic 跨批独立视觉审核", Format: "openai", Model: "isolated-template-vision",
		BaseURL: visual.URL + "/v1", APIKey: "classic-batch-fixture", VisionInput: true, MaxTokens: 1800,
		PriceInputPerM: .01, PriceOutputPerM: .01})
	f.call(http.MethodPut, "/api/seo/v1/sites/"+site.ID+"/template-sources/policy", map[string]any{
		"expected_revision": 0, "settings": map[string]any{"enabled": true, "routes": routes, "batch_size": 12, "interval_hours": 24,
			"directory_operations": map[string]any{
				"adapters": []string{"classic_theme"}, "object_types": []string{"classic_css"}, "themes": []string{policy.Theme},
				"capabilities": []string{"css"}, "auto_implement": true, "auto_publish": true, "review_hours": 24,
				"max_per_hour": 1, "failure_backoff_minutes": 30, "max_repairs": 0,
			}},
	}, "", http.StatusOK)
	defer logTemplateBatchFixture(t, f, staging)
	scheduler := newScheduler(f.s)
	scheduler.tick = 150 * time.Millisecond
	scheduleCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); scheduler.Run(scheduleCtx) }()
	defer func() { cancel(); <-done }()
	var taskID string
	// Allow the real retry backoff and all restored Chromium route reads.
	waitSEOAcceptanceFor(t, 25*time.Minute, "full Classic automatic restore", func() bool {
		var completed bool
		var reason string
		err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(max(task.id),''),
COALESCE(max(shared.end_reason) FILTER(WHERE shared.status IN ('failed','timeout')),''),
COALESCE(bool_or(shared.status='done' AND
 (SELECT count(*) FROM seo.template_dispatches d WHERE (d.site_id,d.task_id)=(task.site_id,task.id)
 AND d.state='restored')=2),false)
FROM seo.template_implementation_runs run JOIN seo.tasks task ON (task.site_id,task.id)=(run.site_id,run.task_id)
JOIN public.tasks shared ON shared.id=task.shared_task_id`).Scan(&taskID, &reason, &completed)
		if err != nil || reason != "" {
			t.Fatalf("Classic runtime ended before complete readback: %s %v", reason, err)
		}
		return completed
	})
	if taskID == "" || writers.Load() != 1 || reviewers.Load() != 1 || visuals.Load() != 3 || public.faults.Load() < 3 {
		t.Fatalf("incomplete Classic chain: task=%s writer=%d code=%d visual=%d late fault=%d",
			taskID, writers.Load(), reviewers.Load(), visuals.Load(), public.faults.Load())
	}
	reviewedMu.Lock()
	assertClassicBatchVisualRoutes(t, routes, reviewed)
	reviewedMu.Unlock()
	assertClassicBatchRuntimeLedger(t, f, taskID, routes, originalCSS, nextCSS, config, policy, fault, replica, public)
}

func classicBatchTextFixture(f *seoImageWorkflowTest, routes []string, original, updated string,
	writers, reviewers *atomic.Int32) seoPlanProvider {
	return func(ref db.SEOProfileRef, _ *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Template != nil {
					break
				}
			}
			draft := input.Template
			if draft == nil || draft.Run.Block != nil || draft.Run.Elementor != nil || draft.Run.Impact != nil ||
				draft.ImpactSummary == nil || draft.ImpactSummary.RouteCount != len(routes) ||
				!wordpress.ValidHash(draft.ImpactSummary.Digest) || !slices.Equal(draft.Run.Policy.Routes, routes[:templateproof.BatchSize]) ||
				len(draft.Run.Files) != 1 || draft.Run.Files[0].Path != "style.css" || draft.Run.Files[0].Text != original || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("Classic writer lost its exact source or bounded projection")
			}
			var result any
			switch input.Definition.Role {
			case db.SEOContentRole:
				if ref.ProfileID != f.profiles[db.SEOContentRole] {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong Classic author")
				}
				writers.Add(1)
				result = map[string]any{"changes": []db.SEOTemplateProposedChange{
					{Path: "style.css", Before: wordpress.Hash([]byte(original)), Text: updated},
				}}
			case db.SEOReviewerRole:
				if ref.ProfileID != f.profiles[db.SEOReviewerRole] || draft.Candidate == nil || len(draft.CandidateFiles) != 1 ||
					draft.CandidateFiles[0].Path != "style.css" || draft.CandidateFiles[0].Text != updated {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong independent code review input")
				}
				reviewers.Add(1)
				result = db.SEOTemplateCodeReview{Candidate: draft.Candidate.Hash, Verdict: "passed", Findings: []string{}}
			default:
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected role %s", input.Definition.Role)
			}
			raw, err := json.Marshal(result)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
				"end_turn", llm.Usage{InputTokens: 300, OutputTokens: 200}, err
		}}, nil
	}
}

type classicBatchPublicTransport struct {
	base      http.RoundTripper
	lateRoute string
	faults    atomic.Int32
}

func (f *classicBatchPublicTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := f.base.RoundTrip(r)
	if err == nil && r.URL.Path == f.lateRoute && r.URL.RawQuery == "" && res.StatusCode == http.StatusInternalServerError &&
		res.Header.Get("X-Artex-Fixture-Classic-Fault") == "late-public" {
		f.faults.Add(1)
	}
	return res, err
}

func assertClassicBatchVisualRoutes(t *testing.T, routes []string, reviewed [][]string) {
	t.Helper()
	if len(reviewed) != 3 {
		t.Fatalf("wrong Classic visual batch count: %d", len(reviewed))
	}
	for number, labels := range reviewed {
		first := number * templateproof.BatchSize
		last := min(first+templateproof.BatchSize, len(routes))
		var expected []string
		for _, route := range routes[first:last] {
			expected = append(expected, route+" · 1440 px", route+" · 412 px")
		}
		if !slices.Equal(slices.Sorted(slices.Values(expected)), slices.Sorted(slices.Values(labels))) {
			t.Fatalf("Classic visual batch %d omitted or mixed routes: %v", number+1, labels)
		}
	}
}

func assertClassicBatchRuntimeLedger(t *testing.T, f *seoImageWorkflowTest, taskID string, routes []string,
	originalCSS, nextCSS string, config seoMountedTheme, policy themeartifact.Policy, fault *themeFixtureDispatchFault,
	replica *isolatedClusterPeer, public *classicBatchPublicTransport) {
	t.Helper()
	ctx := t.Context()
	var impactRaw, releaseRaw []byte
	err := f.pg.QueryRowContext(ctx, `SELECT run.record->'impact',release.record
FROM seo.template_implementation_runs run JOIN seo.template_file_releases release USING(site_id,task_id)
WHERE (run.site_id,run.task_id)=($1,$2)`, f.site.ID, taskID).Scan(&impactRaw, &releaseRaw)
	if err != nil {
		t.Fatal(err)
	}
	var impact db.SEOTemplateImpactManifest
	var release db.SEOTemplateFileRelease
	preview, found, err := f.pg.SEOTemplatePreview(ctx, f.site.ID, taskID)
	if err != nil || !found || json.Unmarshal(impactRaw, &impact) != nil || !impact.Valid() ||
		json.Unmarshal(releaseRaw, &release) != nil || impact.NativeID != "style.css" ||
		!slices.EqualFunc(impact.Routes, routes, func(relation db.SEOTemplateImpactRoute, path string) bool { return relation.Path == path }) ||
		!slices.EqualFunc(release.Artifact.Evidence.Checks, routes, func(check themeartifact.Check, path string) bool { return check.Route == path }) ||
		release.Artifact.TemplateEvidence != impact.Digest || release.Artifact.Target != preview.Target ||
		!release.Artifact.Evidence.BatchEvidence.Valid(routes, impact.Digest) ||
		release.Artifact.Evidence.BatchEvidence.Candidate != preview.Candidate || len(preview.Frames) != 50 ||
		len(release.OriginalObserved) != 25 || len(release.OriginalStyles) != 25 || len(release.OriginalComputed) != 25 {
		t.Fatalf("Classic operation omitted frozen candidate or bound coverage: found=%v err=%v routes=%d previews=%d original=%d css=%d computed=%d",
			found, err, len(release.Artifact.Evidence.Checks), len(preview.Frames), len(release.OriginalObserved), len(release.OriginalStyles), len(release.OriginalComputed))
	}
	before := wordpress.Hash([]byte(originalCSS))
	after := wordpress.Hash([]byte(nextCSS))
	if len(release.Artifact.Changes) != 1 || release.Artifact.Changes[0].Path != "style.css" ||
		release.Artifact.Changes[0].Before != before || release.Artifact.Changes[0].After != after {
		t.Fatal("Classic operation wrote outside the exact frozen stylesheet")
	}
	for index, route := range routes {
		frames := release.OriginalComputed[route]
		if !release.OriginalObserved[route].Valid() ||
			!slices.Contains(release.OriginalStyles[route], wordpress.TemplateStylesheetProof{Path: "style.css", Hash: before}) ||
			len(frames) != 2 || frames[0].Width == frames[1].Width {
			t.Fatalf("original Classic route %s was not frozen for restoration", route)
		}
		for _, frame := range frames {
			if !slices.ContainsFunc(frame.ComputedStyles, func(style wordpress.TemplateComputedStyle) bool {
				return style.Selector == "body" && style.Property == "background" && strings.HasPrefix(style.Value, "rgb(217, 235, 239) ")
			}) {
				t.Fatalf("missing approved original CSS for route %s at %d px", route, frame.Width)
			}
		}
		for _, frame := range preview.Frames[2*index : 2*index+2] {
			if frame.Route != route || !slices.Contains(frame.Stylesheets, wordpress.TemplateStylesheetProof{Path: "style.css", Hash: after}) {
				t.Fatalf("missing approved candidate CSS for route %s at %d px", route, frame.Width)
			}
		}
	}
	var sizes string
	var visualCount int
	err = f.pg.QueryRowContext(ctx, `SELECT
 (SELECT string_agg(jsonb_array_length(record->'routes')::text,',' ORDER BY batch_number)
  FROM seo.template_preview_batches WHERE (site_id,task_id)=($1,$2)),
 (SELECT count(*) FROM seo.template_visual_attempts a JOIN seo.template_visual_results r ON (r.site_id,r.attempt_id)=(a.site_id,a.id)
  WHERE (a.site_id,a.task_id)=($1,$2) AND a.batch_number>0 AND r.record->>'status'='passed')`, f.site.ID, taskID).Scan(&sizes, &visualCount)
	if err != nil || sizes != "12,12,1" || visualCount != 3 {
		t.Fatalf("unexpected Classic batch archive: preview=%s visual=%d err=%v", sizes, visualCount, err)
	}
	var apply, restore, failedRoute string
	var mismatch, applied, restored, writes, operations int
	err = f.pg.QueryRowContext(ctx, `SELECT
 (SELECT string_agg(cardinality(routes)::text,',' ORDER BY batch_number)
  FROM seo.template_readback_batches WHERE task_id=$1 AND action='apply' AND result='verified'),
 (SELECT string_agg(cardinality(routes)::text,',' ORDER BY batch_number)
  FROM seo.template_readback_batches WHERE task_id=$1 AND action='restore' AND result='verified'),
 (SELECT COALESCE(max(failed_route),'') FROM seo.template_readback_batches WHERE task_id=$1
  AND action='apply' AND result='mismatch'),
 (SELECT count(*) FROM seo.template_readback_batches WHERE task_id=$1 AND action='apply' AND batch_number=3
  AND result='mismatch' AND reason='public_render_failure' AND failed_route=$3 AND operation_id=$2),
 count(*) FILTER (WHERE action='apply' AND state='restored' AND operation_id=$2),
 count(*) FILTER (WHERE action='restore' AND state='restored' AND operation_id=$2),
 sum(attempts), count(DISTINCT operation_id)
FROM seo.template_dispatches WHERE task_id=$1`, taskID, release.Artifact.ID, routes[len(routes)-1]).
		Scan(&apply, &restore, &failedRoute, &mismatch, &applied, &restored, &writes, &operations)
	if err != nil || apply != "12,12" || restore != "12,12,1" || failedRoute != routes[len(routes)-1] ||
		mismatch < 3 || applied != 1 || restored != 1 || writes != 2 || operations != 1 {
		t.Fatalf("partial Classic public failure did not restore the complete scope: apply=%s restore=%s route=%s mismatch=%d effects=%d/%d writes=%d operations=%d err=%v",
			apply, restore, failedRoute, mismatch, applied, restored, writes, operations, err)
	}
	if actual := wpFixtureCLI(t, "eval", "echo hash_file('sha256', get_stylesheet_directory() . '/style.css');"); actual != before {
		t.Fatalf("real WordPress did not return to the original stylesheet: %s", actual)
	}
	if fault != nil {
		client, _, err := newSEOThemeWorker(config, policy, themeartifact.RemoteScope{})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := client.Status(ctx, release.Artifact.ID, release.Payload)
		if err != nil || receipt.State != "restored" || receipt.Source != release.Artifact.Source ||
			fault.applies.Load() != 1 || fault.restores.Load() != 1 || fault.statusRequests.Load() < 2 || fault.dropRestore.Load() {
			t.Fatalf("Unix Worker receipt or idempotent recovery: state=%s writes=%d/%d queries=%d err=%v",
				receipt.State, fault.applies.Load(), fault.restores.Load(), fault.statusRequests.Load(), err)
		}
	} else {
		nodes, err := f.pg.SEOTemplateWorkerViews(ctx, f.site.ID, taskID)
		if err != nil || len(nodes) != 2 || !slices.EqualFunc(nodes, release.Workers,
			func(node db.SEOTemplateWorkerState, scope themeartifact.RemoteScope) bool { return node.Scope == scope }) {
			t.Fatalf("Classic frozen remote member coverage: %+v %v", nodes, err)
		}
		for _, node := range nodes {
			client, _, err := newSEOThemeWorker(config, policy, node.Scope)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := client.Status(ctx, release.Artifact.ID, release.Payload)
			if err != nil || receipt.State != "restored" || receipt.Source != release.Artifact.Source ||
				node.State != "restored" || node.CurrentVersion != release.Artifact.Source || node.ApplyAttempts != 1 || node.RestoreAttempts != 1 {
				t.Fatalf("independent mTLS node did not restore the original operation: state=%+v receipt=%+v err=%v", node, receipt, err)
			}
		}
		if replica.sends.Load() != 1 || replica.restores.Load() != 1 || replica.dropRestore.Load() {
			t.Fatalf("replica did not reconcile the single lost restore: writes=%d/%d", replica.sends.Load(), replica.restores.Load())
		}
	}
	t.Logf("25 Classic routes, preview and vision 12/12/1, late public HTTP 500 %d times, one conditional restore, original readback 12/12/1",
		public.faults.Load())
}
