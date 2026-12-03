package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/norma/llm"
)

func TestWordPressTemplateDirectoryRuntime(t *testing.T) {
	if os.Getenv("ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED") != "1" {
		t.Skip("requires the shared WordPress and Chromium template fixture")
	}
	const entry = "/template-directory-entry/"
	type example struct {
		kind, before, after string
		routes              []string
	}
	examples := map[string]example{
		"front-page": {"wp_template", "原标题原生区块", "目录流程更新首页", []string{"/"}},
		"index":      {"wp_template", "目录内页原文", "目录流程更新内页", []string{entry}},
		"header":     {"wp_template_part", "公用页眉原文", "目录流程更新公用页眉", []string{"/", entry}},
	}
	wpFixtureCLI(t, "eval", `
$root = get_theme_root() . '/artex-runtime-block';
$index = file_get_contents($root . '/templates/index.html');
file_put_contents($root . '/templates/index.html', str_replace('原标题原生区块', '目录内页原文', $index));
$header = file_get_contents($root . '/parts/header.html');
file_put_contents($root . '/parts/header.html', $header . "\n<!-- wp:paragraph -->\n<p>公用页眉原文</p>\n<!-- /wp:paragraph -->");
$item = wp_insert_post(array('post_type'=>'page', 'post_status'=>'publish', 'post_title'=>'目录内页',
    'post_name'=>'template-directory-entry'), true);
if (is_wp_error($item) || !$item) { WP_CLI::error('Could not seed a directory route'); }
wp_clean_themes_cache();
`)
	ctx := t.Context()
	site := db.SEOSite{ID: wpFixtureSite, Name: "模板目录共享运行器", Origin: wpFixtureOrigin, Pages: []string{"/", entry}, Language: "zh-cn"}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, "/")
	wp := newWPFixture(t)
	scope := &nativeRuntimeFixtureTransport{base: wp.transport.base}
	f.s.seoWordPressTransport = scope
	credential := wordpress.Credential{Login: "fixture-release", Signing: wp.credential.Signing,
		Password: strings.TrimSpace(string(wpFixtureFile(t, "ARTEX_WP_FIXTURE_RELEASE_PASSWORD")))}
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{
		transport: &wpReleaseFixtureTransport{base: wp.transport.base}, credential: credential,
	})

	staging := t.TempDir()
	mount, err := json.Marshal([]seoMountedTheme{{Site: site.ID, Preview: writeNativeRuntimeRunnerScript(t, staging, "template-directory-preview.cjs")}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(staging, "directory-preview-config.json")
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
			if input.Template == nil || input.Template.Run.Block == nil || input.Template.Run.Impact == nil ||
				!input.Template.Run.Impact.Valid() || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("missing frozen directory manifest and signed native source")
			}
			block := input.Template.Run.Block
			name, _ := strings.CutPrefix(block.BlockID, "artex-runtime-block//")
			want, ok := examples[name]
			if !ok || block.Kind != want.kind || !slices.Equal(input.Template.Run.Policy.Routes, want.routes) ||
				len(input.Template.Run.Evidence) != len(want.routes) || len(input.Template.Run.Files) != 1 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong object or route scope %s: %v", block.BlockID, input.Template.Run.Policy.Routes)
			}
			body := input.Template.Run.Files[0].Text
			changed := strings.Replace(body, want.before, want.after, 1)
			var response any
			switch input.Definition.Role {
			case db.SEOContentRole:
				if ref.ProfileID != f.profiles[db.SEOContentRole] {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong frozen writer")
				}
				writers.Add(1)
				changes := []db.SEOTemplateProposedChange{}
				if changed != body {
					changes = append(changes, db.SEOTemplateProposedChange{Path: "template.html", Before: block.RawHash, Text: changed})
				}
				response = map[string]any{"changes": changes}
			case db.SEOReviewerRole:
				if ref.ProfileID != f.profiles[db.SEOReviewerRole] || input.Template.Candidate == nil ||
					len(input.Template.CandidateFiles) != 1 || input.Template.CandidateFiles[0].Text != changed {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("wrong independent QA candidate")
				}
				reviewers.Add(1)
				response = db.SEOTemplateCodeReview{Candidate: input.Template.Candidate.Hash, Verdict: "passed", Findings: []string{}}
			default:
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected template role %s", input.Definition.Role)
			}
			raw, err := json.Marshal(response)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}},
				"end_turn", llm.Usage{InputTokens: 300, OutputTokens: 200}, err
		}}, nil
	}
	visual := httptest.NewServer(sharedThemeVisualModel(t, f.pg, 0, &visuals))
	defer visual.Close()
	f.bind(db.SEOVisualQARole, db.LLMProfile{Name: "目录模板视觉审核", Format: "openai", Model: "isolated-template-vision",
		BaseURL: visual.URL + "/v1", APIKey: "loopback-fixture", VisionInput: true, MaxTokens: 1800,
		PriceInputPerM: .01, PriceOutputPerM: .01})
	api := "/api/seo/v1/sites/" + site.ID + "/template-sources"
	f.call(http.MethodPut, api+"/policy", map[string]any{"expected_revision": 0, "settings": map[string]any{
		"enabled": true, "include_assets": false, "routes": []string{"/", entry}, "batch_size": 1, "interval_hours": 24,
		"directory_operations": map[string]any{"adapters": []string{"block_theme"}, "object_types": []string{"wp_template", "wp_template_part"},
			"themes": []string{"artex-runtime-block"}, "capabilities": []string{"block_markup"}, "auto_implement": true,
			"auto_publish": true, "review_hours": 24, "max_per_hour": 4, "failure_backoff_minutes": 30, "max_repairs": 1},
	}}, "", http.StatusOK)

	defer func() {
		if t.Failed() {
			var stages []byte
			if err := f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(task.state,stage.stage_type,stage.state,
stage.output_snapshot->>'error') ORDER BY stage.created_at),'[]'::jsonb)
FROM seo.tasks task JOIN seo.task_stages stage ON (task.site_id,task.id)=(stage.site_id,stage.seo_task_id) WHERE task.site_id=$1`,
				site.ID).Scan(&stages); err == nil {
				t.Logf("directory stage states: %s", stages)
			}
			if raw, err := os.ReadFile(filepath.Join(staging, "native-preview.log")); err == nil {
				t.Logf("isolated preview: %.3000s", raw)
			}
		}
	}()

	scheduler := newScheduler(f.s)
	scheduler.tick = 150 * time.Millisecond
	scheduleCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); scheduler.Run(scheduleCtx) }()
	defer func() { cancel(); <-done }()
	waitSEOAcceptanceFor(t, 145*time.Second, "three verified directory operations", func() bool {
		var complete int
		err := f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.template_dispatches WHERE site_id=$1
AND state='verified' AND action='apply'`, site.ID).Scan(&complete)
		if err != nil {
			t.Fatal(err)
		}
		return complete >= len(examples)
	})
	const origin = "artex-runtime-block//"
	rows, err := f.pg.QueryContext(ctx, `SELECT run.record#>>'{native_block,block_id}', run.record->'evidence_versions',
jsonb_array_length(op.record#>'{evidence,affected_routes}'),
op.record#>>'{evidence,impact_manifest_sha256}',run.record#>>'{impact,digest}'
FROM seo.template_native_releases op JOIN seo.template_implementation_runs run USING(site_id,task_id)
WHERE op.site_id=$1 AND op.action='apply'`, site.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := make(map[string]bool)
	for rows.Next() {
		var object string
		var raw []byte
		var paths int
		var signedManifest, frozenManifest string
		if err := rows.Scan(&object, &raw, &paths, &signedManifest, &frozenManifest); err != nil {
			t.Fatal(err)
		}
		kind, _ := strings.CutPrefix(object, origin)
		want, ok := examples[kind]
		var evidence map[string]string
		if !ok || seen[kind] || paths != len(want.routes) || signedManifest != frozenManifest || !wordpress.ValidHash(signedManifest) ||
			json.Unmarshal(raw, &evidence) != nil || len(evidence) != len(want.routes) {
			t.Fatalf("unexpected or duplicated directory operation %s for %s", object, raw)
		}
		for _, route := range want.routes {
			if !wordpress.ValidID(evidence[route]) {
				t.Fatalf("signed route %s missing for %s", route, object)
			}
		}
		seen[kind] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || writers.Load() < 3 || reviewers.Load() != 3 || visuals.Load() != 3 || scope.posts.Load() != 3 {
		t.Fatalf("expected three scheduled unique verified updates: seen=%v writes=%d models=%d/%d/%d",
			seen, scope.posts.Load(), writers.Load(), reviewers.Load(), visuals.Load())
	}
	var view db.SEOTemplateCatalogView
	if err := json.Unmarshal(f.call(http.MethodGet, api, nil, "", http.StatusOK), &view); err != nil || len(view.Operations) != 3 {
		t.Fatalf("template operations view did not expose the three logical objects: %v %+v", err, view.Operations)
	}
	t.Log("isolated directory Runtime applied three distinct native objects and verified the shared header on both routes")
}
