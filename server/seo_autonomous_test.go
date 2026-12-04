package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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

func editorialTestDraft(input db.SEOEditorialInput, revised bool) db.SEOArticleDraft {
	draft := db.SEOArticleDraft{
		Brief: "Explain the evidence in this test capture", Title: "Captured topic", Description: "Scope of the captured topic",
		H1: "Captured topic", Intent: "informational", Keywords: []string{"captured topic"}, Schema: []string{"Article"},
		Sections: []db.SEOArticleSection{
			{Level: 2, Heading: "Overview", Paragraphs: []string{"The capture describes the topic. Wait... 12x34 -- A & B. 1990--1999 --- Straße."}},
			{Level: 2, Heading: "Details", Paragraphs: []string{"Review the stored evidence before drawing conclusions."}},
		},
		FAQ:       []db.SEOArticleFAQ{},
		Citations: []db.SEOArticleCitation{{Claim: "The capture describes the topic.", EvidenceID: input.Sources[0].ID}},
		Links:     []db.SEOArticleLink{}, Image: db.SEOArticleImage{Purpose: "Summarize the information", Alt: "Overview of the captured topic"},
		PageIssues: []string{}, IntentGaps: []string{}, Preserved: []string{}, RepairTargets: []string{},
		ExpectedBenefits: []string{"Better explanation of the topic"}, Risks: []string{},
	}
	if input.Mode == "update" {
		draft.PageIssues = []string{"The current captured article is brief"}
		draft.Preserved = []string{"The original topic"}
		draft.RepairTargets = []string{"Explain the supporting context"}
		draft.Sections[0].Paragraphs = append(draft.Sections[0].Paragraphs, "The revised guide explains the evidence in context.")
		if input.Original != nil && slices.ContainsFunc(input.Original.Blocks, func(block db.SEOOriginalBlock) bool {
			return block.Text == "The revised guide explains the evidence in context."
		}) {
			draft.Sections[0].Paragraphs = append(draft.Sections[0].Paragraphs, "The source also supports this additional explanation.")
		}
	}
	if revised {
		draft.Title = fmt.Sprintf("Updated captured topic v%d", input.ProposalRevision)
		draft.Sections[1].Paragraphs[0] = "Check the relevant capture and verify any remaining uncertainty."
	}
	return draft
}

func editorialTestReview(draft db.SEOArticleDraft, blocked bool) db.SEOArticleReview {
	report := db.SEOArticleReview{Status: "passed", Dimensions: map[string]string{},
		Blocking: []db.SEOQAIssue{}, Warnings: []string{}, Verified: slices.Clone(draft.Citations),
		Unsupported: []string{}, Gaps: []string{}, RepairInstructions: []string{},
	}
	for _, dimension := range db.SEOQADimensions() {
		report.Dimensions[dimension] = "passed"
	}
	if blocked {
		report.Status, report.Dimensions["content_quality"] = "conditional", "conditional"
		report.Blocking = []db.SEOQAIssue{{Dimension: "content_quality", Location: "Details", Problem: "Clarify what the source supports"}}
		report.RepairInstructions = []string{"Add a more precise description"}
	}
	return report
}

func TestSEOEditorialContractsRejectForgedEvidenceAndPass(t *testing.T) {
	editorial := &db.SEOEditorialInput{Mode: "create", TargetPath: "/new",
		Sources: []db.SEOEditorialSource{{ID: "capture", Paths: []string{"/"}, Data: json.RawMessage(`{"title":"Captured topic"}`)}},
	}
	input := db.SEOWorkflowInput{Editorial: editorial, SEOTaskDetails: db.SEOTaskDetails{Scope: db.SEOTaskScope{Paths: []string{"/", "/new"}}}}
	draft := editorialTestDraft(*editorial, false)
	raw, _ := json.Marshal(draft)
	stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{Type: "write"}}
	if _, _, err := parseEditorialOutput(string(raw), stage, input); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(string(raw), `"capture"`, `"invented"`, 1),
		strings.Replace(string(raw), `"links":[]`, `"links":[{"path":"/outside","anchor":"Outside"}]`, 1),
		strings.Replace(string(raw), `"brief":`, `"publish":true,"brief":`, 1),
	} {
		if _, _, err := parseEditorialOutput(invalid, stage, input); err == nil {
			t.Fatal("unsupported author output was accepted")
		}
	}
	editorial.Prior = &db.SEOArticleVersion{Draft: draft}
	stage.Type = "final_qa"
	report := editorialTestReview(draft, false)
	raw, _ = json.Marshal(report)
	if _, _, err := parseEditorialOutput(string(raw), stage, input); err != nil {
		t.Fatal(err)
	}
	delete(report.Dimensions, "cannibalization")
	raw, _ = json.Marshal(report)
	if _, _, err := parseEditorialOutput(string(raw), stage, input); err == nil {
		t.Fatal("passing QA omitted a mandatory dimension")
	}
	report = editorialTestReview(draft, false)
	report.Unsupported = []string{"An unsupported statement"}
	raw, _ = json.Marshal(report)
	if _, _, err := parseEditorialOutput(string(raw), stage, input); err == nil {
		t.Fatal("passing QA had an unsupported statement")
	}
}

func TestSEOAutonomousContentThroughSharedWorkflow(t *testing.T) {
	testSEOAutonomousWorkflow(t, false, nil)
}

func TestSEOReleaseBlockedBeforeWordPress(t *testing.T) {
	testSEOAutonomousWorkflow(t, true, nil)
}

type seoReleaseWorkflowFixture struct {
	transport     *wpReleaseFixtureTransport
	credential    wordpress.Credential
	sourceUpdates bool
	pilotLifetime time.Duration
}

func testSEOAutonomousWorkflow(t *testing.T, release bool, wp *seoReleaseWorkflowFixture) {
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}, dir: t.TempDir()}
	if err := m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	e := NewEngine(m)
	defer func() {
		cancel()
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := e.Wait(stop); err != nil {
			t.Error(err)
		}
	}()
	s := &Server{m: m, engine: e, ctx: ctx, jwtKey: []byte("autonomy-fixture"), skillDir: "../skills"}
	s.llmHealth, _ = newLLMHealthRegistry(ctx, nil)
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	newPath := "/new"
	site := db.SEOSite{ID: "alpha", Name: "Alpha", Origin: "https://alpha.example", Language: "en"}
	if wp != nil {
		site.ID, site.Origin, newPath = wpFixtureSite, wpFixtureOrigin, "/r504-workflow/"
		s.seoWordPressTransport = wp.transport
	}
	site.Pages = []string{"/", newPath, "/old"}
	if wp != nil {
		site.Pages = append(site.Pages, "/r601-revoked/")
		if wp.sourceUpdates {
			site.Pages = append(site.Pages, seoSourceUpdatePaths...)
		}
	}
	if _, err := pg.RegisterSEOSite(ctx, site); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.RegisterSEOSite(ctx, db.SEOSite{ID: "beta", Name: "Beta", Origin: "https://beta.example"}); err != nil {
		t.Fatal(err)
	}
	const owner = "26a9a26a-6785-4da6-bc77-442dfa7aedcc"
	rawSession := []byte(strings.Repeat("q", 32))
	token := base64.RawURLEncoding.EncodeToString(rawSession)
	hash := sha256.Sum256(rawSession)
	if _, err := pg.Exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,'fixture-owner','$argon2id$v=19$fixture',now())`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES($1,$2,'site_owner',now(),now())`, site.ID, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES
('alpha-root',$1,$2||'/',now(),now(),'{}'),('alpha-old',$1,$2||'/old',now(),now(),'{}')`, site.ID, site.Origin); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES
('root-version',$1,'alpha-root',now()-interval '1 minute',
 '{"response_status":200,"signals":{"title":"Captured topic"}}'::jsonb || jsonb_build_object('final_url',$2::text||'/')),
('old-version',$1,'alpha-old',now()-interval '1 minute',
 '{"response_status":200,"content":{"status":"complete","truncated":false,"metadata":{"title":"Original"},
  "blocks":[{"kind":"paragraph","text":"The original topic."}]}}'::jsonb || jsonb_build_object('final_url',$2::text||'/old'))`,
		site.ID, site.Origin); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.account_sessions(token_hash,account_id,auth_version,created_at,expires_at)
VALUES($1,$2,1,now(),now()+interval '1 hour')`, hex.EncodeToString(hash[:]), owner); err != nil {
		t.Fatal(err)
	}
	profiles := map[string]int64{}
	for _, role := range []string{db.SEOMasterRole, db.SEOPlanningRole, db.SEOTechnicalRole, db.SEOResearchRole, db.SEOContentRole, db.SEOReviewerRole, db.SEORepairerRole, db.SEOFinalQARole} {
		id, err := pg.SaveProfile(&db.LLMProfile{Name: role, Format: "ollama", Model: "model-" + role, PriceInputPerM: 0.1, PriceOutputPerM: 0.2})
		if err != nil {
			t.Fatal(err)
		}
		profiles[role] = id
		if _, err := pg.SaveSEOModelBinding(ctx, db.SEOModelBinding{Role: role, PrimaryProfileID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.enableSEOSharedTasks(func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(modelCtx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Definition.Key != "" {
					break
				}
			}
			if profiles[input.Definition.Role] != ref.ProfileID || profile.Model != "model-"+input.Definition.Role || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("incorrect scoped model or unexpected tools")
			}
			if input.Goal == "R5 acceptance control" && input.Definition.Key == "master" {
				<-modelCtx.Done()
				return llm.Message{}, "", llm.Usage{}, modelCtx.Err()
			}
			var result any
			switch input.Definition.Key {
			case "master", "plan-1":
				key, role := "check", db.SEOTechnicalRole
				if strings.Contains(input.Goal, "sustained decline") {
					key, role = "research", db.SEOResearchRole
				}
				if input.Definition.Key == "master" {
					result = workflowMasterResult{Summary: "Review the capture", Objectives: []string{"Use the recorded topic"},
						Roles: []string{role}, Gaps: []string{}}
				} else {
					step := db.SEOWorkflowStageSpec{Key: key, Role: role, Purpose: "Read the capture",
						Acceptance: "Ground claims", Paths: input.Scope.Paths[:1], DependsOn: []string{}, Priority: 8, TokenBudget: 6500}
					result = db.SEOWorkflowPlan{Stages: []db.SEOWorkflowStageSpec{step}}
				}
			case "g1-check", "g1-research":
				details := `{"check":"http_status","severity":"info","finding":"The capture returned HTTP 200","next_check":"Review the content"}`
				if input.Definition.Key == "g1-research" {
					details = `{"focus":"page","finding":"The capture provides the current version","next_check":"Compare archived observations"}`
				}
				for _, source := range input.Tools {
					if source.Name == seoReadPages && source.Status == "observed" {
						path, _ := json.Marshal(input.Scope.Paths[0])
						raw := strings.Replace(specialistFixtureOutput(details, source.ID), `"path":"/"`, `"path":`+string(path), 1)
						result = json.RawMessage(raw)
						break
					}
				}
			default:
				editorial := input.Editorial
				if editorial == nil || len(editorial.Sources) == 0 {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("missing frozen editorial sources")
				}
				switch input.Definition.Role {
				case db.SEOContentRole:
					result = editorialTestDraft(*editorial, false)
					if wp != nil && wp.sourceUpdates {
						result = seoSourceUpdateDraft(*editorial)
					}
				case db.SEORepairerRole:
					if len(editorial.Issues) == 0 || len(editorial.RepairInstructions) == 0 {
						return llm.Message{}, "", llm.Usage{}, fmt.Errorf("repair did not receive blocking feedback")
					}
					result = editorialTestDraft(*editorial, true)
				case db.SEOReviewerRole, db.SEOFinalQARole:
					if editorial.Prior == nil || len(input.Context) != 0 {
						return llm.Message{}, "", llm.Usage{}, fmt.Errorf("review context was incomplete or carried another verdict")
					}
					blockedThrough := 1
					if editorial.Mode == "update" {
						blockedThrough = 4
						if wp != nil {
							blockedThrough = 2
							if wp.sourceUpdates {
								blockedThrough = 0
							}
						}
					}
					blocked := input.Definition.Role == db.SEOReviewerRole && editorial.ProposalRevision <= blockedThrough
					result = editorialTestReview(editorial.Prior.Draft, blocked)
				}
			}
			if result == nil {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("no response for %s", input.Definition.Key)
			}
			body, err := json.Marshal(result)
			if err != nil {
				return llm.Message{}, "", llm.Usage{}, err
			}
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(string(body))}},
				"end_turn", llm.Usage{InputTokens: 40, OutputTokens: 20}, nil
		}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", "")
	handler := s.Handler()
	call := func(method, path, body, key string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "https://workspace.example"+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: seoMemberCookie, Value: token})
		req.Header.Set("Origin", "https://workspace.example")
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	siteBase := "/api/seo/v1/sites/" + site.ID
	base := siteBase + "/autonomous"
	change := db.SEOAutonomousPolicyChange{Enabled: true, Settings: db.SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: []string{newPath, "/old"}, AllowedActions: []string{"create_body_draft", "update_body_blocks"},
		AllowedLanguages: []string{"en"}, MaxDailyProposals: 3, MaxDailyRepairs: 5, MaxDailyOperations: 2,
		MaxTaskTokens: 220000, MaxDailyTokens: 450000, MaxRepairRounds: 3,
	}}
	if wp != nil {
		change.Settings.MaxDailyProposals, change.Settings.MaxDailyRepairs, change.Settings.MaxDailyOperations = 4, 8, 4
		change.Settings.MaxDailyTokens = 1_200_000
		change.Settings.AllowedPaths = append(change.Settings.AllowedPaths, "/r601-revoked/")
		if wp.sourceUpdates {
			change.Settings.AllowedPaths = seoSourceUpdatePaths
			change.Settings.AllowedActions = []string{"update_body_blocks"}
			change.Settings.MaxDailyProposals, change.Settings.MaxDailyOperations = 6, 6
		}
	}
	body, _ := json.Marshal(change)
	call("PUT", base+"/policy", string(body), "", 200)
	call("GET", "/api/seo/v1/sites/beta/autonomous", "", "", 404)
	if release {
		t.Setenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT", "")
		settings := db.SEOReleaseSettings{Enabled: true, Types: []string{"post"}, Statuses: []string{"publish"},
			Paths: []string{newPath}, Actions: []string{wordpress.PublishDraft}, DailyPublishes: 1, DailyOperations: 2,
			TaskTokens: 220000, DailyTokens: 450000, DailyCost: 1000000, FinalQA: true, IndependentModels: true, Readback: true}
		if wp != nil {
			settings.Actions = append(settings.Actions, wordpress.UpdateReleased)
			settings.Paths = append(settings.Paths, "/r601-revoked/")
			settings.Replan, settings.Rollback, settings.DailyUpdates, settings.DailyOperations = true, true, 3, 5
			settings.DailyTokens = 1_200_000
			if wp.sourceUpdates {
				settings.Paths, settings.Actions = seoSourceUpdatePaths, []string{wordpress.UpdateReleased}
				settings.Replan, settings.Rollback = false, false
				settings.DailyPublishes, settings.DailyUpdates, settings.DailyOperations = 0, 4, 4
			}
		}
		raw, _ := json.Marshal(db.SEOReleasePolicyChange{Settings: settings})
		call("PUT", base+"/release-policy", string(raw), "", 200)
		call("PUT", base+"/release-policy", string(raw), "", 409)
		call("GET", "/api/seo/v1/sites/beta/autonomous/releases", "", "", 404)
		if wp != nil {
			armSEOReleaseFixture(t, s, site, owner, *wp)
			if wp.sourceUpdates {
				runSEOSourceUpdateAcceptance(t, s, site, owner, wp, call)
				return
			}
		}
	}
	waitForProposal := func(mode, path string, want string) db.SEOAutonomousProposal {
		t.Helper()
		request := fmt.Sprintf(`{"goal":"Write from captured sources","content":{"mode":%q,"target_path":%q,"language":"en"}}`, mode, path)
		call("POST", base+"/tasks", request, "autonomous-fixture-"+mode, 202)
		var workspace db.SEOAutonomousWorkspace
		if err := json.Unmarshal(call("GET", base, "", "", 200), &workspace); err != nil || len(workspace.Proposals) == 0 {
			t.Fatal(err)
		}
		id := workspace.Proposals[0].ProposalID
		deadline := time.Now().Add(35 * time.Second)
		var detail db.SEOAutonomousProposal
		for time.Now().Before(deadline) {
			detail = db.SEOAutonomousProposal{}
			if err := json.Unmarshal(call("GET", base+"/proposals/"+id, "", "", 200), &detail); err != nil {
				t.Fatal(err)
			}
			if detail.Task.State == "failed" || detail.Task.State == "completed" {
				break
			}
			if wp != nil && wp.transport.hideReceipts.Load() {
				ledger, err := pg.GetSEOSharedTask(ctx, site.ID, detail.Task.TaskID)
				if err == nil && ledger.Workflow != nil && ledger.Workflow.Recovery == "wordpress_delivery_unknown" {
					wp.transport.hideReceipts.Store(false)
				}
			}
			time.Sleep(60 * time.Millisecond)
		}
		if detail.Task.State != want {
			t.Fatalf("workflow state: %+v", detail.Task)
		}
		return detail
	}
	var beforeCreate int32
	if wp != nil {
		beforeCreate = wp.transport.posts.Load()
		host := s.engine.seoHostStage
		var reserved atomic.Bool
		s.engine.seoHostStage = func(ctx context.Context, stage db.SEOClaimedWorkflowStage, token string) (db.SEOWorkflowOutput, error) {
			if stage.Type == db.SEOReleaseStage && reserved.CompareAndSwap(false, true) {
				if _, _, err := s.prepareSEORelease(ctx, stage, token, wordpress.StageDraft, nil); err != nil {
					return db.SEOWorkflowOutput{}, err
				}
				s.engine.cancelExec(i64s(stage.SharedTaskID), context.Canceled)
				return db.SEOWorkflowOutput{}, context.Canceled
			}
			return host(ctx, stage, token)
		}
		interrupt := func() {
			var shared int64
			if err := pg.QueryRowContext(ctx, `SELECT shared_task_id FROM seo.tasks
WHERE site_id=$1 AND state='running'`, site.ID).Scan(&shared); err != nil {
				t.Errorf("locate the worker to interrupt after remote commit: %v", err)
				return
			}
			wp.transport.hideReceipts.Store(true)
			s.engine.cancelExec(i64s(shared), context.Canceled)
		}
		wp.transport.interruptAfterCommit.Store(&interrupt)
		defer wp.transport.interruptAfterCommit.Store(nil)
	}
	approved := waitForProposal("create", newPath, "completed")
	a := approved.Approval
	if release {
		var detail db.SEOSharedTask
		if err := json.Unmarshal(call("GET", siteBase+"/tasks/"+approved.Task.TaskID, "", "", 200), &detail); err != nil {
			t.Fatal(err)
		}
		if detail.AutonomousApproval == nil || detail.Workflow == nil || len(detail.Workflow.Stages) == 0 {
			t.Fatalf("unexpected release state: %+v", detail)
		}
		last := detail.Workflow.Stages[len(detail.Workflow.Stages)-1]
		var releaseOutput db.SEOReleaseSummary
		if last.Type != db.SEOReleaseStage || last.Model != nil || last.Dispatch != nil || last.Output == nil ||
			json.Unmarshal(last.Output.Result, &releaseOutput) != nil {
			t.Fatalf("invalid shared release stage: %+v", last)
		}
		if wp != nil {
			if wp.transport.interruptAfterCommit.Load() != nil || wp.transport.posts.Load() != beforeCreate+2 {
				t.Fatal("interrupted worker must recover the existing draft receipt and publish exactly once")
			}
			if len(detail.Releases) != 2 || len(detail.Monitoring) != 1 || releaseOutput.Action != wordpress.PublishDraft ||
				releaseOutput.Status != "verified" || releaseOutput.Observed == nil || releaseOutput.Observed.URL != site.Origin+newPath {
				t.Fatalf("shared runtime did not establish two verified operations and a monitor: %+v", releaseOutput)
			}
			var reclaimed bool
			if err := pg.QueryRowContext(ctx, `SELECT op.fence_hash<>sent.claim_hash FROM seo.release_operations op
JOIN seo.release_send_evidence sent ON (sent.site_id,sent.operation_id)=(op.site_id,op.id)
WHERE op.site_id=$1 AND op.task_id=$2 AND op.action='create_reviewed_draft'`, site.ID, approved.Task.TaskID).Scan(&reclaimed); err != nil || !reclaimed {
				t.Fatalf("the first unsigned reservation did not resume under a new fenced claim: %v", err)
			}
			if last.Revision < 2 {
				t.Fatal("draft response recovery did not preserve a separate scheduled attempt")
			}
			if _, err := pg.ReleaseSearchWindows(ctx, site.ID, site.Origin+newPath, releaseOutput.Observed.At, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			t.Run("NativeTypographyEntersMonitoring", func(t *testing.T) {
				if releaseOutput.Public == nil || releaseOutput.Public.BodyComparison != "wordpress-texturize-v1" ||
					releaseOutput.Public.BodyStatus != "matched" {
					t.Fatalf("native typography did not verify the published page: %+v", releaseOutput.Public)
				}
				var checks int
				if err := pg.QueryRowContext(ctx, `SELECT count(*) FROM seo.release_execution_events
WHERE (site_id,operation_id)=($1,$2) AND event IN ('readback_pending','delivery_unknown')`, site.ID, releaseOutput.ID).Scan(&checks); err != nil || checks != 0 {
					t.Fatalf("native typography consumed a publish recovery attempt: %d %v", checks, err)
				}
			})
			s.scheduleSEOReleaseMonitoring(ctx)
			s.reconcileConcurrency()
			deadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(deadline) {
				var updated db.SEOSharedTask
				if err := json.Unmarshal(call("GET", siteBase+"/tasks/"+approved.Task.TaskID, "", "", 200), &updated); err != nil {
					t.Fatal(err)
				}
				if len(updated.Monitoring) == 1 {
					monitor := updated.Monitoring[0]
					if monitor.Observation != nil {
						if monitor.Task == "" || monitor.Observation.Status != "observed" ||
							monitor.Observation.Public == nil || monitor.Observation.Public.Status != 200 ||
							monitor.Observation.WordPress == nil || monitor.Observation.WordPress.Hash != releaseOutput.Observed.Hash {
							t.Fatalf("unverified published page monitoring: %+v", monitor.Observation)
						}
						runSEOReleaseAcceptance(t, s, site, owner, token, wp, releaseOutput, approved.Task.TaskID, call)
						return
					}
				}
				time.Sleep(80 * time.Millisecond)
			}
			t.Fatal("the shared monitoring task did not archive a result")
		}
		if releaseOutput.Reason != "wrt30_blocked" || len(detail.Releases) != 0 {
			t.Fatalf("release did not stop at the pilot gate: %+v", last)
		}
		var view db.SEOReleaseWorkspace
		if err := json.Unmarshal(call("GET", base+"/releases", "", "", 200), &view); err != nil ||
			view.PilotReady || !view.CanManage || view.Policy == nil || !view.Policy.Enabled || len(view.Releases) != 0 {
			t.Fatalf("unexpected release workspace: %+v, %v", view, err)
		}
		if _, err := pg.PendingReleaseMonitoring(ctx); err != nil {
			t.Fatal(err)
		}
		return
	}
	if a == nil || a.ActorType != "system_policy" || a.ProposalRevision != 2 || len(a.RepairModels) != 1 ||
		a.WriterModel.Selected.ProfileID == a.FinalModel.Selected.ProfileID {
		t.Fatalf("repair and independent approval did not bind the final version: %+v", a)
	}
	proof := db.SEOAutonomousProof{ApprovalID: a.ID, ApprovalVersion: a.Version, SiteID: a.SiteID,
		ProposalRevision: a.ProposalRevision, PolicyRevision: a.PolicyRevision, TargetRevision: a.TargetRevision,
		QAHash: a.QAHash, ContentHash: a.ContentHash, SourceHash: a.SourceHash, Action: a.AllowedActions[0]}
	verify := func(input db.SEOAutonomousProof) error {
		tx, err := pg.BeginSEOBridge(ctx, site.ID, owner)
		if err != nil {
			return err
		}
		defer tx.Close()
		_, err = tx.VerifyAutonomousApproval(input)
		return err
	}
	if err := verify(proof); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`UPDATE seo.autonomous_approvals SET expires_at=expires_at+interval '1 hour' WHERE id=$1`, a.ID); err == nil {
		t.Fatal("issued approval was mutable")
	}
	forged := proof
	forged.QAHash = strings.Repeat("0", 64)
	if err := verify(forged); !errors.Is(err, db.ErrSEOAutonomousConflict) {
		t.Fatalf("unbound proof accepted: %v", err)
	}
	call("POST", base+"/approvals/"+a.ID+"/revoke", `{"reason":"fixture_revocation"}`, "", 200)
	if err := verify(proof); !errors.Is(err, db.ErrSEOAutonomousConflict) {
		t.Fatalf("revoked proof accepted: %v", err)
	}
	blocked := waitForProposal("update", "/old", "failed")
	if blocked.Approval != nil || blocked.Task.EndReason != "auto_review_blocked" || blocked.Run.Original == nil {
		t.Fatalf("repair exhaustion did not preserve the original and block approval: %+v", blocked.Task)
	}
	var repairs, reviews int
	for _, stage := range blocked.Stages {
		if stage.Type == "repair" {
			repairs++
		}
		if stage.Type == "review" {
			reviews++
		}
	}
	if repairs != 3 || reviews != 4 {
		t.Fatalf("unexpected retry ledger: %d repairs, %d reviews", repairs, reviews)
	}
	change.Revision, change.Enabled = 1, false
	body, _ = json.Marshal(change)
	call("PUT", base+"/policy", string(body), "", 200)
	call("POST", base+"/tasks", `{"goal":"Try again","content":{"mode":"update","target_path":"/old","language":"en"}}`, "policy-disabled", 409)
	if _, err := pg.Exec(`UPDATE seo.autonomous_policy_versions SET enabled=true WHERE site_id='alpha' AND revision=2`); err == nil {
		t.Fatal("historical site policy was mutable")
	}
}

func armSEOReleaseFixture(t *testing.T, s *Server, site db.SEOSite, owner string, wp seoReleaseWorkflowFixture) {
	t.Helper()
	client, err := wordpress.New(site.Origin, site.ID, wp.credential, wp.transport)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := client.DiscoverCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := client.GetReleaseIdentity(t.Context(), profile.Identity)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.m.pg.BeginSEOBridge(t.Context(), site.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	c, err := tx.SaveConnection(profile, wp.credential)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	lifetime := wp.pilotLifetime
	if lifetime <= 0 {
		lifetime = 15 * time.Minute
	}
	pilot := wpReleasePilot{Site: c.Site, Connection: c.ID, ConnectionRevision: c.Revision, Remote: c.Remote,
		Profile: c.ProfileHash, Capability: identity.Revision, Expires: time.Now().Add(lifetime),
		PilotEvidence: wordpress.Hash([]byte("isolated R5 fixture configuration"))}
	path := filepath.Join(t.TempDir(), "pilot.json")
	raw, _ := json.Marshal(pilot)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT", "1")
	t.Setenv("ARTEX_SEO_WORDPRESS_RELEASE_PILOT_FILE", path)
}
