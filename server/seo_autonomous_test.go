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
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

func editorialTestDraft(input db.SEOEditorialInput, revised bool) db.SEOArticleDraft {
	draft := db.SEOArticleDraft{
		Brief: "Explain the evidence in this test capture", Title: "Captured topic", Description: "Scope of the captured topic",
		H1: "Captured topic", Intent: "informational", Keywords: []string{"captured topic"}, Schema: []string{"Article"},
		Sections: []db.SEOArticleSection{
			{Level: 2, Heading: "Overview", Paragraphs: []string{"The capture describes the topic."}},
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
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	site := db.SEOSite{ID: "alpha", Name: "Alpha", Origin: "https://alpha.example", Pages: []string{"/", "/new", "/old"}, Language: "en"}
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
	for _, statement := range []string{
		`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES ('26a9a26a-6785-4da6-bc77-442dfa7aedcc','fixture-owner','$argon2id$v=19$fixture',now())`,
		`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
          VALUES ('alpha','26a9a26a-6785-4da6-bc77-442dfa7aedcc','site_owner',now(),now())`,
		`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES
          ('alpha-root','alpha','https://alpha.example/',now(),now(),'{}'),('alpha-old','alpha','https://alpha.example/old',now(),now(),'{}');
          INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES
          ('root-version','alpha','alpha-root',now()-interval '1 minute','{"response_status":200,"final_url":"https://alpha.example/","signals":{"title":"Captured topic"}}'),
          ('old-version','alpha','alpha-old',now()-interval '1 minute','{"response_status":200,"final_url":"https://alpha.example/old","content":
          {"status":"complete","truncated":false,"metadata":{"title":"Original"},"blocks":[{"kind":"paragraph","text":"The original topic."}]}}')`,
	} {
		if _, err := pg.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pg.Exec(`INSERT INTO seo.account_sessions(token_hash,account_id,auth_version,created_at,expires_at)
VALUES($1,$2,1,now(),now()+interval '1 hour')`, hex.EncodeToString(hash[:]), owner); err != nil {
		t.Fatal(err)
	}
	profiles := map[string]int64{}
	for _, role := range []string{db.SEOMasterRole, db.SEOPlanningRole, db.SEOTechnicalRole, db.SEOContentRole, db.SEOReviewerRole, db.SEORepairerRole, db.SEOFinalQARole} {
		id, err := pg.SaveProfile(&db.LLMProfile{Name: role, Format: "ollama", Model: "model-" + role})
		if err != nil {
			t.Fatal(err)
		}
		profiles[role] = id
		if _, err := pg.SaveSEOModelBinding(ctx, db.SEOModelBinding{Role: role, PrimaryProfileID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.enableSEOSharedTasks(func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, msg := range req.Messages {
				if msg.Role == llm.RoleUser && json.Unmarshal([]byte(msg.Text()), &input) == nil && input.Definition.Key != "" {
					break
				}
			}
			if profiles[input.Definition.Role] != ref.ProfileID || profile.Model != "model-"+input.Definition.Role || len(req.Tools) != 0 {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("incorrect scoped model or unexpected tools")
			}
			var result any
			switch input.Definition.Key {
			case "master":
				result = json.RawMessage(`{"summary":"Review the capture","objectives":["Use the recorded topic"],"roles":["seo_technical"],"gaps":[]}`)
			case "plan-1":
				result = json.RawMessage(`{"stages":[{"key":"check","role":"seo_technical","purpose":"Read the capture","acceptance":"Ground claims","paths":["/"],"depends_on":[],"priority":8,"token_budget":6500}]}`)
			case "g1-check":
				for _, source := range input.Tools {
					if source.Name == seoReadPages && source.Status == "observed" {
						result = json.RawMessage(specialistFixtureOutput(`{"check":"http_status","severity":"info","finding":"The capture returned HTTP 200","next_check":"Review the content"}`, source.ID))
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
				case db.SEORepairerRole:
					if len(editorial.Issues) == 0 || len(editorial.RepairInstructions) == 0 {
						return llm.Message{}, "", llm.Usage{}, fmt.Errorf("repair did not receive blocking feedback")
					}
					result = editorialTestDraft(*editorial, true)
				case db.SEOReviewerRole, db.SEOFinalQARole:
					if editorial.Prior == nil || len(input.Context) != 0 {
						return llm.Message{}, "", llm.Usage{}, fmt.Errorf("review context was incomplete or carried another verdict")
					}
					blocked := input.Definition.Role == db.SEOReviewerRole && (editorial.ProposalRevision == 1 || editorial.Mode == "update")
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
	const base = "/api/seo/v1/sites/alpha/autonomous"
	change := db.SEOAutonomousPolicyChange{Enabled: true, Settings: db.SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: []string{"/new", "/old"}, AllowedActions: []string{"create_body_draft", "update_body_blocks"},
		AllowedLanguages: []string{"en"}, MaxDailyProposals: 3, MaxDailyRepairs: 5, MaxDailyOperations: 2,
		MaxTaskTokens: 220000, MaxDailyTokens: 450000, MaxRepairRounds: 3,
	}}
	body, _ := json.Marshal(change)
	call("PUT", base+"/policy", string(body), "", 200)
	call("GET", "/api/seo/v1/sites/beta/autonomous", "", "", 404)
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
			time.Sleep(60 * time.Millisecond)
		}
		if detail.Task.State != want {
			t.Fatalf("workflow state: %+v", detail.Task)
		}
		return detail
	}
	approved := waitForProposal("create", "/new", "completed")
	a := approved.Approval
	if a == nil || a.ActorType != "system_policy" || a.ProposalRevision != 2 || len(a.RepairModels) != 1 ||
		a.WriterModel.Selected.ProfileID == a.FinalModel.Selected.ProfileID {
		t.Fatalf("repair and independent approval did not bind the final version: %+v", a)
	}
	proof := db.SEOAutonomousProof{ApprovalID: a.ID, ApprovalVersion: a.Version, SiteID: a.SiteID,
		ProposalRevision: a.ProposalRevision, PolicyRevision: a.PolicyRevision, TargetRevision: a.TargetRevision,
		QAHash: a.QAHash, ContentHash: a.ContentHash, SourceHash: a.SourceHash, Action: a.AllowedActions[0]}
	verify := func(input db.SEOAutonomousProof) error {
		tx, err := pg.BeginSEOBridge(ctx, "alpha", owner)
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
