package server

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

const workflowRegressionPlan = `{"stages":[
{"key":"research","role":"seo_researcher","purpose":"Review known observations","acceptance":"Cite site evidence","paths":["/"],"depends_on":[],"priority":8,"token_budget":5500},
{"key":"technical","role":"seo_technical","purpose":"Review recorded technical signals","acceptance":"Cite a page version","paths":["/"],"depends_on":["research"],"priority":7,"token_budget":5500}]}`

func TestScopedSEOPlanRejectsInvalidContracts(t *testing.T) {
	scope := db.SEOTaskScope{Origin: "https://alpha.example", Paths: []string{"/"}}
	models := map[string]db.SEOModelSnapshot{
		db.SEOResearchRole:  {Budget: db.SEOModelBudget{StageTokens: db.SEOWorkflowStageCap}},
		db.SEOTechnicalRole: {Budget: db.SEOModelBudget{StageTokens: db.SEOWorkflowStageCap}},
	}
	stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{Type: "plan"}, Models: models}
	input := db.SEOWorkflowInput{SEOTaskDetails: db.SEOTaskDetails{Scope: scope}, Roles: []string{db.SEOResearchRole, db.SEOTechnicalRole}}
	if _, _, err := parseWorkflowOutput(workflowRegressionPlan, stage, input); err != nil {
		t.Fatalf("valid DAG: %v", err)
	}
	for _, tc := range []struct{ name, raw string }{
		{"unknown", strings.Replace(workflowRegressionPlan, `"key":"research"`, `"key":"research","shell":"forbidden"`, 1)},
		{"duplicate", strings.Replace(workflowRegressionPlan, `"priority":8`, `"priority":8,"priority":4`, 1)},
		{"case variant", strings.Replace(workflowRegressionPlan, `"key":"research"`, `"key":"research","Role":"seo_technical"`, 1)},
		{"missing", strings.Replace(workflowRegressionPlan, `"priority":8,`, "", 1)},
		{"scope", strings.Replace(workflowRegressionPlan, `["/"]`, `["/unapproved"]`, 1)},
		{"cycle", strings.Replace(workflowRegressionPlan, `"depends_on":[]`, `"depends_on":["technical"]`, 1)},
		{"unknown dependency", strings.Replace(workflowRegressionPlan, `"depends_on":["research"]`, `"depends_on":["missing"]`, 1)},
		{"ungranted role", strings.Replace(workflowRegressionPlan, `"seo_technical"`, `"seo_wordpress"`, 1)},
		{"budget", strings.Replace(workflowRegressionPlan, `"token_budget":5500`, `"token_budget":10001`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := parseWorkflowOutput(tc.raw, stage, input); err == nil {
				t.Fatal("accepted an invalid plan")
			}
		})
	}
	input.Roles = []string{db.SEOResearchRole}
	if _, _, err := parseWorkflowOutput(workflowRegressionPlan, stage, input); err == nil {
		t.Fatal("planner ignored the master's selected role set")
	}
}

func TestSEOWorkflowOutputBindsEvidenceAndPath(t *testing.T) {
	input := db.SEOWorkflowInput{
		SEOTaskDetails: db.SEOTaskDetails{Scope: db.SEOTaskScope{Paths: []string{"/", "/news"}}},
		Tools:          []db.SEOWorkflowTool{{Name: seoReadPages, Status: "observed", ID: "observed-root", Paths: []string{"/"}}},
	}
	const raw = `{"summary":"Observed","observations":[{"path":"/","text":"Captured signal","evidence_ids":["observed-root"]}],"recommendations":[],"gaps":[]}`
	if _, _, err := parseWorkflowFindings(raw, false, input); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(raw, "observed-root", "invented", 1),
		strings.Replace(raw, `"path":"/"`, `"path":"/news"`, 1),
		strings.Replace(raw, `"gaps":[]`, `"gaps":[],"needs_replan":true`, 1),
	} {
		if _, _, err := parseWorkflowFindings(bad, false, input); err == nil {
			t.Fatal("accepted unsupported evidence or specialist replan directive")
		}
	}
}

func TestSEOWorkflowPriorResultsRespectStagePaths(t *testing.T) {
	prior := db.SEOWorkflowStage{Key: "research", Role: db.SEOResearchRole, Type: "specialist",
		Definition: db.SEOWorkflowStageSpec{Paths: []string{"/", "/news"}},
		Output: &db.SEOWorkflowOutput{Result: json.RawMessage(`{"summary":"Both pages","observations":[
{"path":"/news","text":"News signal","evidence_ids":["news"]},
{"path":"/","text":"Home signal","evidence_ids":["home"]}],"gaps":["Whole site gap"]}`)}}
	filtered, err := workflowPriorResults([]db.SEOWorkflowStage{prior}, []string{"/"})
	if err != nil {
		t.Fatal(err)
	}
	var visible []workflowPrior
	if err := json.Unmarshal(filtered, &visible); err != nil || len(visible) != 1 {
		t.Fatalf("scoped context unavailable: %v", err)
	}
	row := visible[0]
	if len(row.Paths) != 1 || row.Paths[0] != "/" || row.Summary != "" || len(row.Gaps) != 0 ||
		len(row.Observations) != 1 || row.Observations[0].Path != "/" || row.Observations[0].Evidence[0] != "home" {
		t.Fatalf("stage received evidence outside its paths: %+v", row)
	}
}

type seoWorkflowFixtureProvider struct {
	complete func(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
}

func (p seoWorkflowFixtureProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.complete(ctx, req)
}

func (p seoWorkflowFixtureProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, fmt.Errorf("unexpected streaming call"))
	}
}

func TestSEOWorkflowThroughSharedEngineAndAPI(t *testing.T) {
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}, dir: t.TempDir()}
	if err := m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	e := NewEngine(m)
	defer func() {
		cancel()
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := e.Wait(shutdown); err != nil {
			t.Error(err)
		}
	}()
	key := []byte("workflow-fixture-signing-key")
	s := &Server{m: m, engine: e, ctx: ctx, jwtKey: key, skillDir: "../skills"}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	site := db.SEOSite{ID: "alpha", Name: "Alpha", Origin: "https://alpha.example", Pages: []string{"/", "/guide", "/unselected"}}
	if _, err := pg.RegisterSEOSite(ctx, site); err != nil {
		t.Fatal(err)
	}
	seedSpecialistWorkflowEvidence(t, pg)
	roleKeys := make([]string, 0, len(workflowSpecialistFixtures))
	specs := make(map[string]workflowSpecialistFixture, len(workflowSpecialistFixtures))
	plan := db.SEOWorkflowPlan{}
	for i, fixture := range workflowSpecialistFixtures {
		roleKeys = append(roleKeys, fixture.role)
		key := strings.TrimPrefix(fixture.role, "seo_")
		specs["g1-"+key] = fixture
		stage := db.SEOWorkflowStageSpec{Key: key, Role: fixture.role, Purpose: "Review the captured evidence",
			Acceptance: "Return the typed role artifact", Paths: []string{"/"}, DependsOn: []string{},
			Priority: 10 - i, TokenBudget: 8500}
		switch fixture.role {
		case db.SEOInternalLinkRole:
			stage.Paths = append(stage.Paths, "/guide")
		case db.SEOContentRole:
			stage.DependsOn = []string{"keyword_research"}
		case db.SEOWordPressRole:
			stage.DependsOn = []string{"on_page"}
		}
		plan.Stages = append(plan.Stages, stage)
	}
	graph, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	master, err := json.Marshal(workflowMasterResult{Summary: "Review SEO", Objectives: []string{"Inspect evidence"},
		Roles: roleKeys, Gaps: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	s.engine.seoRegistry.connect = func(context.Context, *db.MCPServer) (mcpClient, error) {
		t.Error("the isolated workflow opened an unconfigured MCP connection")
		return nil, fmt.Errorf("unexpected connection")
	}
	refs := map[string]int64{}
	for _, role := range append([]string{db.SEOMasterRole, db.SEOPlanningRole}, roleKeys...) {
		id, err := pg.SaveProfile(&db.LLMProfile{Name: role, Format: "ollama", Model: role + "-model", PriceInputPerM: 1})
		if err != nil {
			t.Fatal(err)
		}
		refs[role] = id
		if _, err := pg.SaveSEOModelBinding(ctx, db.SEOModelBinding{Role: role, PrimaryProfileID: id}); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	received := map[string]int{}
	if err := s.enableSEOSharedTasks(func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		return seoWorkflowFixtureProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			var input db.SEOWorkflowInput
			for _, message := range req.Messages {
				if message.Role == llm.RoleUser && json.Unmarshal([]byte(message.Text()), &input) == nil && input.Definition.Key != "" {
					break
				}
			}
			role := input.Definition.Role
			if input.Scope.Origin != site.Origin || role == "" || refs[role] != ref.ProfileID ||
				profile.Model != role+"-model" || len(req.Tools) != 0 || req.MaxTokens <= 0 ||
				strings.Contains(string(input.Context), "unselected") {
				return llm.Message{}, "", llm.Usage{}, fmt.Errorf("actor context did not match the frozen profile and site")
			}
			mu.Lock()
			received[input.Definition.Key]++
			mu.Unlock()
			var result string
			switch input.Definition.Key {
			case "master":
				result = string(master)
			case "plan-1":
				result = string(graph)
			case "summary-1":
				if !strings.Contains(string(input.Context), "Fixture editorial brief") ||
					!strings.Contains(string(input.Context), "Recheck the latest approved object version") {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("master did not receive the specialist results")
				}
				result = `{"summary":"Reviewed the site evidence","observations":[],"recommendations":[],"gaps":["External data unavailable"],"needs_replan":false}`
			default:
				fixture, ok := specs[input.Definition.Key]
				if !ok || input.Definition.ContractVersion != db.SEOSpecialistContractVersion {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("specialist did not receive an admitted contract")
				}
				if role == db.SEOContentRole && !strings.Contains(string(input.Context), "fixture query") {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("content did not receive the scoped keyword result")
				}
				var evidence, market string
				for _, source := range input.Tools {
					if strings.Contains(string(source.Data), "unselected-sentinel") || strings.Contains(string(source.Data), "private-marker") {
						return llm.Message{}, "", llm.Usage{}, fmt.Errorf("out-of-scope or private fields reached the stage")
					}
					if source.Name == fixture.tool && source.Status == "observed" && strings.Contains(string(source.Data), fixture.fact) {
						evidence = source.ID
					}
					if source.Name == seoReadMarket && source.Status == "observed" && strings.Contains(string(source.Data), "search_volume") {
						market = source.ID
					}
				}
				if evidence == "" || role == db.SEOKeywordRole && market == "" {
					return llm.Message{}, "", llm.Usage{}, fmt.Errorf("specialist %s did not receive its captured evidence", role)
				}
				if role == db.SEOKeywordRole {
					result = specialistFixtureOutput(fixture.details, evidence, market)
				} else {
					result = specialistFixtureOutput(fixture.details, evidence)
				}
			}
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(result)}},
				"end_turn", llm.Usage{InputTokens: 40, OutputTokens: 12}, nil
		}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	token, err := signJWT(key)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	request := func(method, path, body string, expected int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", "r501-workflow-fixture")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != expected {
			t.Fatalf("%s %s returned %d: %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var accepted db.SEOSharedTask
	raw := request("POST", "/api/seo/v1/tasks", `{"site_id":"alpha","kind":"workflow","goal":"Inspect the known page signals","paths":["/","/guide"]}`, 202)
	if err := json.Unmarshal(raw, &accepted); err != nil || accepted.Kind != db.SEOWorkflowKind || accepted.SharedTaskID == nil {
		t.Fatalf("workflow admission payload: %v", err)
	}
	request("GET", "/api/seo/v1/sites/other/tasks/"+accepted.ID, "", 404)
	path := "/api/seo/v1/sites/alpha/tasks/" + accepted.ID
	deadline := time.Now().Add(30 * time.Second)
	var result db.SEOSharedTask
	for time.Now().Before(deadline) {
		if err := json.Unmarshal(request("GET", path, "", 200), &result); err != nil {
			t.Fatal(err)
		}
		if result.State == "completed" || result.State == "failed" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	expectStages := len(specs) + 3
	if result.State != "completed" || result.Workflow == nil || len(result.Workflow.Stages) != expectStages ||
		len(result.Workflow.Report) == 0 || result.Workflow.Usage.InputTokens != 40*expectStages ||
		result.Workflow.Usage.CostEUR == nil || *result.Workflow.Usage.CostEUR <= 0 {
		t.Fatalf("workflow did not reach a metered final report: %+v", result.Workflow)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, stage := range result.Workflow.Stages {
		if received[stage.Key] != 1 {
			t.Fatalf("%s dispatched %d times", stage.Key, received[stage.Key])
		}
		if stage.Type == "specialist" {
			var output workflowSpecialistResult
			if stage.Output == nil || json.Unmarshal(stage.Output.Result, &output) != nil ||
				output.ContractVersion != 2 || len(output.Artifacts) != 1 || len(output.Artifacts[0].Basis) == 0 {
				t.Fatalf("task API lost the typed result for %s", stage.Role)
			}
			if stage.Role == db.SEOKeywordRole && (len(output.Artifacts[0].Basis) != 2 ||
				string(output.Artifacts[0].Basis[1].Facts["search_volume"]) != "250") {
				t.Fatal("keyword metrics were not attached from the stored version")
			}
		}
	}
	var metered int
	if err := pg.QueryRow(`SELECT count(*) FROM public.llm_usage WHERE task_id=$1`, i64s(*accepted.SharedTaskID)).Scan(&metered); err != nil || metered != expectStages {
		t.Fatalf("shared model usage ledger: %d %v", metered, err)
	}
}
