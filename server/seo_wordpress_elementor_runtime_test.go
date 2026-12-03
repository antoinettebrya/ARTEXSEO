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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
	"github.com/Autumn-27/norma/llm"
)

type elementorCanaryTransport struct {
	base           http.RoundTripper
	plans          atomic.Int32
	sends          atomic.Int32
	lookupFailures atomic.Int32
	restoreID      atomic.Pointer[string]
}

func (x *elementorCanaryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var deployment int32
	if r.Method == http.MethodPost {
		if strings.HasSuffix(r.URL.Path, "/preflight") {
			x.plans.Add(1)
		}
		if r.URL.Path == "/wp-json/artexseo/v3/template-deployments" {
			deployment = x.sends.Add(1)
		}
	}
	if id := x.restoreID.Load(); id != nil && r.Method == http.MethodGet &&
		r.URL.Path == "/wp-json/artexseo/v3/template-deployments/"+*id && x.lookupFailures.CompareAndSwap(0, 1) {
		return nil, context.DeadlineExceeded
	}
	response, err := x.base.RoundTrip(r)
	if deployment != 2 || err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return response, err
	}
	var receipt wordpress.TemplateDeploymentReceipt
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil || !wordpress.ValidID(receipt.OperationID) || !wordpress.ValidID(receipt.Parent) {
		return nil, errors.New("the second deployment was not a signed native restoration")
	}
	// Simulate the already-applied restoration losing its HTTP response and
	// the first original-operation GET timing out. Native saves must not repeat.
	x.restoreID.Store(&receipt.OperationID)
	return nil, context.DeadlineExceeded
}

func TestSEOElementorSharedRecovery(t *testing.T) {
	dir := os.Getenv("ARTEX_WP_ELEMENTOR_RUNTIME_DIR")
	if dir == "" {
		t.Skip("requires integrations/wordpress/test/elementor-runtime.sh")
	}
	for _, scenario := range []string{"directory_short_cache", "short_cache", "conflict", "revoked", "persistent_cache_lost_restore"} {
		t.Run(scenario, func(t *testing.T) { testElementorSharedRecovery(t, dir, scenario) })
	}
}

func testElementorSharedRecovery(t *testing.T, dir, scenario string) {
	ctx := t.Context()
	const route = "/native-elementor/"
	object, err := strconv.ParseInt(os.Getenv("ARTEX_WP_ELEMENTOR_OBJECT"), 10, 64)
	if err != nil || object < 1 {
		t.Fatalf("fixture object: %v", err)
	}
	runner := filepath.Join(dir, "preview")
	if _, err := os.Stat(runner); err != nil {
		t.Fatal(err)
	}
	fixtureCLI := func(site, action string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, site+"-wp-cli"),
			append([]string{"eval-file", "/var/www/html/wp-content/elementor-fixture.php", action, strconv.FormatInt(object, 10)}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated %s %s: %s: %v", site, action, out, err)
		}
	}
	for _, fixture := range []string{"target", "preview"} {
		fixtureCLI(fixture, "runtime-set-heading")
		fixtureCLI(fixture, "unlock")
	}
	directory := scenario == "directory_short_cache"
	fault := scenario
	if directory {
		fault = "short_cache"
	}
	fixtureCLI("target", "runtime-fail-published", fault)
	wp := newWPFixture(t)
	site := db.SEOSite{ID: wpFixtureSite, Name: "原生 Elementor 验收", Origin: wpFixtureOrigin, Pages: []string{"/", route}, Language: "zh-cn"}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, route)
	scope := &elementorCanaryTransport{base: wp.transport.base}
	f.s.seoWordPressTransport = scope
	armSEOReleaseFixture(t, f.s, site, f.owner, seoReleaseWorkflowFixture{transport: &wpReleaseFixtureTransport{base: scope}, credential: wp.credential})
	client, err := wordpress.New(site.Origin, site.ID, wp.credential, scope)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := client.DiscoverCapabilities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(ctx, profile.Identity)
	if err != nil {
		t.Fatal(err)
	}
	live, err := client.DiscoverActiveTemplate(ctx, identity, route)
	if err != nil || live.Status != "resolved" || live.Builder == nil {
		t.Fatalf("live discovery: %+v %v", live, err)
	}
	target := wordpress.ElementorDeploymentTarget{ObjectID: object, ObjectType: "page", DocumentType: "wp-page", Path: route}
	before, err := client.ReadElementorDocument(ctx, identity, target)
	if err != nil {
		t.Fatal(err)
	}

	mount := filepath.Join(t.TempDir(), "preview.json")
	raw, _ := json.Marshal([]seoMountedTheme{{Site: site.ID, Preview: runner}})
	if err := os.WriteFile(mount, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_THEME_SOURCE_CONFIG", mount)
	var writer, review, visual atomic.Int32
	const changed = "隔离运行器已审核标题"
	const name = "document.json"
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, _ *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Template != nil {
					break
				}
			}
			if input.Template == nil || input.Template.Run.Elementor == nil || len(input.Template.Run.Files) != 1 ||
				len(input.Template.Run.Native) != 1 || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, errors.New("native document was not frozen into independent role input")
			}
			template := input.Template
			doc := template.Run.Elementor
			if doc.ObjectID != object || template.Run.Native[0].Route != route || template.Run.Files[0].Path != name {
				return llm.Message{}, "", llm.Usage{}, errors.New("incorrect source scope")
			}
			if directory {
				impact := template.Run.Impact
				if impact == nil || !impact.Valid() || impact.Adapter != wordpress.TemplateElementorAdapter ||
					impact.Kind != "elementor_page" || impact.NativeID != strconv.FormatInt(object, 10) ||
					impact.Installation != identity.Remote || impact.Coverage != "complete" ||
					len(impact.Routes) != 1 || impact.Routes[0].Path != route ||
					impact.Routes[0].Relationship != "builder_document" || !wordpress.ValidID(impact.Routes[0].Observation) {
					return llm.Message{}, "", llm.Usage{}, errors.New("Elementor directory roles did not receive the signed discovered object and frozen route")
				}
			}
			edit := wordpress.ElementorEdits{Contract: wordpress.ElementorEditContract, SourceHash: doc.SourceHash,
				Changes: []wordpress.ElementorEdit{{Node: "caab002", Field: "title", Value: json.RawMessage(strconv.Quote(changed))}}}
			patch, _ := json.Marshal(edit)
			var output any
			if input.Definition.Role == db.SEOContentRole && ref.ProfileID == f.profiles[db.SEOContentRole] {
				output = map[string]any{"changes": []db.SEOTemplateProposedChange{{Path: name, Before: template.Run.Files[0].Hash, Text: string(patch)}}}
				writer.Add(1)
			} else if input.Definition.Role == db.SEOReviewerRole && ref.ProfileID == f.profiles[db.SEOReviewerRole] &&
				template.Candidate != nil && len(template.CandidateFiles) == 1 &&
				strings.Contains(template.CandidateFiles[0].Text, changed) {
				output = db.SEOTemplateCodeReview{Candidate: template.Candidate.Hash, Verdict: "passed", Findings: []string{}}
				review.Add(1)
			} else {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("unexpected role or no exact patch: %s", input.Definition.Role)
			}
			raw, err := json.Marshal(output)
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(raw))}}, "end_turn",
				llm.Usage{InputTokens: 400, OutputTokens: 200}, err
		}}, nil
	}
	visualModel := httptest.NewServer(sharedThemeVisualModel(t, f.pg, 2, &visual))
	defer visualModel.Close()
	f.bind(db.SEOVisualQARole, db.LLMProfile{Name: "原生视觉独立审核", Format: "openai", Model: "isolated-template-vision",
		BaseURL: visualModel.URL + "/v1", APIKey: "loopback-fixture", VisionInput: true, MaxTokens: 1800, PriceInputPerM: .01, PriceOutputPerM: .01})
	settings := db.SEOTemplateDiscoverySettings{Enabled: true, Paths: []string{route}, Batch: 1, IntervalHours: 24}
	if directory {
		settings.Directory = &db.SEOTemplateDirectorySettings{
			Adapters: []string{wordpress.TemplateElementorAdapter}, ObjectTypes: []string{"elementor_page"},
			Themes: []string{live.Theme}, Capabilities: []string{"elementor_slots"},
			AutoImplement: true, AutoPublish: true, ReviewHours: 24, MaxPerHour: 2, FailureBackoffMinutes: 30, MaxRepairs: 1,
		}
	} else {
		settings.Implementation = &db.SEOTemplateImplementationSettings{
			Theme: live.Theme, Routes: []string{route}, Files: []string{name}, ElementorID: object, AutoPublish: true,
		}
	}
	api := "/api/seo/v1/sites/" + site.ID + "/template-sources"
	f.call(http.MethodPut, api+"/policy", db.SEOTemplateDiscoveryChange{Settings: settings}, "", http.StatusOK)
	defer func() {
		if t.Failed() {
			var rows []byte
			_ = f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(task.state,stage.stage_type,
               stage.state,stage.output_snapshot->>'error',stage.output_snapshot->'result') ORDER BY stage.created_at),'[]'::jsonb)
               FROM seo.tasks task JOIN seo.task_stages stage ON (task.site_id,task.id)=(stage.site_id,stage.seo_task_id) WHERE task.site_id=$1`, site.ID).Scan(&rows)
			t.Logf("stage states: %s", string(rows))
			_ = f.pg.QueryRowContext(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_array(route,status,reason)),'[]'::jsonb) FROM seo.template_source_versions WHERE site_id=$1`, site.ID).Scan(&rows)
			t.Logf("source states: %s", string(rows))
			if out, err := os.ReadFile(filepath.Join(dir, "renderer.log")); err == nil {
				t.Logf("renderer errors: %s", string(out))
			}
		}
	}()
	startScheduler := func() func() {
		scheduler := newScheduler(f.s)
		scheduler.tick = 150 * time.Millisecond
		run, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); scheduler.Run(run) }()
		return func() { cancel(); <-done }
	}
	stop := startScheduler()
	defer func() { stop() }()
	var taskID string
	waitSEOAcceptanceFor(t, 55*time.Second, "native Elementor Scheduler admission", func() bool {
		err := f.pg.QueryRowContext(ctx, `SELECT task_id FROM seo.template_implementation_runs WHERE site_id=$1`, site.ID).Scan(&taskID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil
	})
	waitSEOAcceptanceFor(t, 45*time.Second, "first stale HTTP 200 and durable retry", func() bool {
		var waiting bool
		err := f.pg.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM seo.template_dispatches dispatch
JOIN seo.template_native_readback_observations readback USING(site_id,operation_id)
WHERE (dispatch.site_id,dispatch.task_id,dispatch.action)=($1,$2,'apply')
AND dispatch.state='readback_pending' AND dispatch.next_at IS NOT NULL AND readback.result='mismatch')`, site.ID, taskID).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	stop()
	if scenario == "conflict" {
		fixtureCLI("target", "runtime-set-heading", "人工并发更改 Elementor")
	}
	if scenario == "revoked" {
		tx, err := f.pg.BeginSEOBridge(ctx, site.ID, f.owner)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Close()
		_, err = tx.SaveSEOTemplatePolicy(db.SEOBridgeMember{ID: f.owner, Role: "site_owner", Revision: 1}, db.SEOTemplateDiscoveryChange{Revision: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	stop = startScheduler()
	var task db.SEOSharedTask
	waitSEOAcceptanceFor(t, 75*time.Second, "native Elementor canary", func() bool {
		task = f.status(taskID)
		return task.State == "failed" || task.State == "completed"
	})
	if scenario == "conflict" || scenario == "revoked" {
		reason := "template_release_conflict"
		if scenario == "revoked" {
			reason = "template_restore_authority_changed"
		}
		if task.State != "failed" || task.EndReason != reason || scope.sends.Load() != 1 {
			t.Fatalf("state=%s reason=%s POSTs=%d", task.State, task.EndReason, scope.sends.Load())
		}
		if scenario == "conflict" {
			live, err := client.ReadElementorDocument(ctx, identity, target)
			var title string
			for _, slot := range live.Slots {
				if slot.Node == "caab002" && slot.Field == "title" {
					if err := json.Unmarshal(slot.Value, &title); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err != nil || live.SourceHash == before.SourceHash || title != "人工并发更改 Elementor" {
				t.Fatalf("concurrent Elementor change not preserved: title=%q hash=%s %v", title, live.SourceHash, err)
			}
		}
		return
	}
	if task.State != "completed" || writer.Load() != 1 || review.Load() != 1 || visual.Load() != 1 {
		t.Fatalf("state=%s reason=%s writer=%d code=%d visual=%d", task.State, task.EndReason, writer.Load(), review.Load(), visual.Load())
	}
	proof, exists, err := f.pg.SEOTemplatePreview(ctx, site.ID, taskID)
	if err != nil || !exists || len(proof.Frames) != 2 || !wordpress.ValidHash(proof.NativeTarget) {
		t.Fatalf("two real frames required: %+v %v", proof, err)
	}
	loadOperation := func(action string) wordpress.TemplateDeployment {
		t.Helper()
		var raw []byte
		var op wordpress.TemplateDeployment
		err := f.pg.QueryRowContext(ctx, `SELECT record FROM seo.template_native_releases WHERE (site_id,task_id,action)=($1,$2,$3)`,
			site.ID, taskID, action).Scan(&raw)
		if err != nil || json.Unmarshal(raw, &op) != nil || !wordpress.ValidID(op.OperationID) {
			t.Fatalf("missing %s command in shared workflow ledger: %v", action, err)
		}
		return op
	}
	apply := loadOperation("apply")
	if fault == "short_cache" {
		var verified, restored, mismatches int
		err := f.pg.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state='verified' AND attempts=1),count(*) FILTER (WHERE action='restore'),
(SELECT count(*) FROM seo.template_native_readback_observations WHERE (site_id,operation_id,result)=($1,$3,'mismatch'))
FROM seo.template_dispatches WHERE (site_id,task_id)=($1,$2)`, site.ID, taskID, apply.OperationID).Scan(&verified, &restored, &mismatches)
		if err != nil || verified != 1 || restored != 0 || mismatches != 1 || scope.sends.Load() != 1 ||
			!client.VerifyElementorPublicSlots(ctx, route, before, apply, false) {
			t.Fatalf("short cache: verified=%d restore=%d mismatches=%d POSTs=%d error=%v", verified, restored, mismatches, scope.sends.Load(), err)
		}
		if directory {
			var view db.SEOTemplateCatalogView
			if err := json.Unmarshal(f.call(http.MethodGet, api, nil, "", http.StatusOK), &view); err != nil ||
				len(view.Operations) != 1 || view.Operations[0].NativeID != strconv.FormatInt(object, 10) {
				t.Fatalf("directory view did not expose the discovered native document: %+v %v", view.Operations, err)
			}
			var frozen string
			err := f.pg.QueryRowContext(ctx, `SELECT record#>>'{impact,digest}'
FROM seo.template_implementation_runs WHERE (site_id,task_id)=($1,$2)`, site.ID, taskID).Scan(&frozen)
			actual, readErr := client.ReadElementorDocument(ctx, identity, target)
			if err != nil || readErr != nil || !wordpress.ValidHash(frozen) ||
				proof.ImpactManifest != frozen || apply.Evidence.ImpactManifest != frozen ||
				len(apply.Evidence.AffectedRoutes) != 1 || apply.Evidence.AffectedRoutes[0] != route ||
				scope.plans.Load() != 1 || proof.NativeTarget != actual.SourceHash || actual.SourceHash == before.SourceHash ||
				actual.AuthorID != before.AuthorID || actual.URL != before.URL {
				t.Fatalf("discovered Elementor operation did not bind preview and native readback to one impact manifest: %v %v", err, readErr)
			}
			t.Log("directory selected native Elementor document from signed discovery and verified the original operation after short cache lag")
		}
		return
	}
	restored := loadOperation("restore")
	var restoredEvents, lostEvents int
	err = f.pg.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event='restored'), count(*) FILTER (WHERE event='delivery_unknown')
FROM seo.template_native_release_events WHERE (site_id,operation_id)=($1,$2)`, site.ID, restored.OperationID).Scan(&restoredEvents, &lostEvents)
	if err != nil || restoredEvents != 1 || lostEvents != 1 || apply.TargetVersion != proof.NativeTarget || restored.Parent != apply.OperationID ||
		restored.BaseVersion != apply.TargetVersion || restored.TargetVersion != before.SourceHash ||
		scope.plans.Load() != 1 || scope.sends.Load() != 2 || scope.lookupFailures.Load() != 1 {
		t.Fatalf("native restore was not recovered: restored=%d unknown=%d preflights=%d posts=%d lost reads=%d error=%v",
			restoredEvents, lostEvents, scope.plans.Load(), scope.sends.Load(), scope.lookupFailures.Load(), err)
	}
	var writes, completed, lostResponses int
	err = f.pg.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM seo.template_dispatches WHERE (site_id,task_id)=($1,$2) AND attempts=1),
(SELECT count(*) FROM seo.template_dispatches WHERE (site_id,task_id)=($1,$2) AND state='restored'),
(SELECT count(*) FROM seo.template_dispatch_events WHERE (site_id,operation_id)=($1,$3) AND state='delivery_unknown' AND reason LIKE 'response_lost:%')`,
		site.ID, taskID, restored.OperationID).Scan(&writes, &completed, &lostResponses)
	if err != nil || writes != 2 || completed != 2 || lostResponses != 1 {
		t.Fatalf("durable native recovery ledger: sends=%d terminal=%d lost responses=%d error=%v", writes, completed, lostResponses, err)
	}
	var mismatches int
	err = f.pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.template_native_readback_observations
WHERE (site_id,operation_id,result)=($1,$2,'mismatch')`, site.ID, apply.OperationID).Scan(&mismatches)
	if err != nil || mismatches != 3 {
		t.Fatalf("persistent HTTP 200 observations did not survive restarting Scheduler: %d, %v", mismatches, err)
	}
	verified, err := client.ReadElementorDocument(ctx, identity, target)
	if err != nil || verified.SourceHash != before.SourceHash || verified.AuthorID != before.AuthorID || verified.URL != before.URL ||
		!client.VerifyElementorPublicSlots(ctx, route, before, apply, true) {
		t.Fatalf("original native version and independent public render were not restored: %v", err)
	}
	t.Logf("verified original native document and public render for task %s, apply %s, restore %s", taskID, apply.OperationID, restored.OperationID)
}
