package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

func seoRuntimeTestDSN(t *testing.T) string {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	target, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid test PostgreSQL URL")
	}
	name := "artex_seo_test_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	target.Path = "/" + name
	isolated := target.String()
	t.Cleanup(func() {
		if t.Skipped() {
			return
		}
		target.Path = "/postgres"
		admin, err := sql.Open("pgx", target.String())
		if err != nil {
			t.Error(err)
			return
		}
		defer admin.Close()
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`); err != nil {
			t.Error(err)
		}
	})
	return isolated
}

func seoRuntimeTestDB(t *testing.T) *db.DB {
	t.Helper()
	pg, err := db.Open(seoRuntimeTestDSN(t))
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	t.Cleanup(func() { pg.Close() })
	if err := pg.InitSecrets(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return pg
}

func TestSEOSharedWorkerThroughAuthenticatedQueueAndRestart(t *testing.T) {
	t.Run("shared manager", func(t *testing.T) {
		testSEOSharedWorkerThroughAuthenticatedQueueAndRestart(t, false)
	})
	t.Run("SEO product", func(t *testing.T) {
		testSEOSharedWorkerThroughAuthenticatedQueueAndRestart(t, true)
	})
}

func testSEOSharedWorkerThroughAuthenticatedQueueAndRestart(t *testing.T, product bool) {
	pg := seoRuntimeTestDB(t)
	type modelCall struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Tools     []any  `json:"tools"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Details  db.SEOTaskDetails `json:"-"`
		Evidence seoPlanningInputs `json:"-"`
	}
	calls := make(chan modelCall, 8)
	firstCancelled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call modelCall
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil || len(call.Messages) != 2 ||
			call.Messages[1].Role != "user" || json.Unmarshal([]byte(call.Messages[1].Content), &call.Details) != nil ||
			len(call.Details.Scope.Paths) == 0 {
			t.Errorf("unexpected request to the fixture model: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input struct{ Evidence seoPlanningInputs }
		if err := json.Unmarshal([]byte(call.Messages[1].Content), &input); err != nil {
			t.Errorf("decode planner evidence: %v", err)
		}
		call.Evidence = input.Evidence
		calls <- call
		if call.Details.Scope.Origin == "https://alpha.example" {
			<-r.Context().Done()
			close(firstCancelled)
			return
		}
		body, _ := json.Marshal(map[string]any{"steps": []db.SEOPlanStep{
			{Path: call.Details.Scope.Paths[0], Action: "Improve the headings"},
		}})
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":30,"completion_tokens":12}}`, body)
	}))
	defer upstream.Close()

	key := []byte("seo-r2-fixture-session-key")
	token, err := signJWT(key)
	if err != nil {
		t.Fatal(err)
	}
	newServer := func(enabled bool) (*Server, func()) {
		m := &Manager{pg: pg, tasks: map[string]*Task{}, legacyHistoryOnly: product}
		ctx, cancel := context.WithCancel(context.Background())
		e := NewEngine(m)
		s := &Server{m: m, engine: e, ctx: ctx, jwtKey: key, skillDir: "../skills"}
		if product {
			if err := s.prepareSEORegistry(); err != nil {
				cancel()
				t.Fatal(err)
			}
		}
		e.SetAuthoritativeAgentResolver(func(task *Task) (*agent.Planner, *agent.Worker) {
			if task != nil && task.Domain == db.TaskDomainSEO {
				t.Error("shared SEO task reached the legacy agent resolver")
			}
			return nil, nil
		})
		if enabled {
			if err := s.enableSEOSharedTasks(newSEOPlanProvider()); err != nil {
				cancel()
				t.Fatal(err)
			}
		}
		return s, func() {
			cancel()
			ctx, cleanup := context.WithTimeout(context.Background(), 5*time.Second)
			defer cleanup()
			if err := e.Wait(ctx); err != nil {
				t.Errorf("stop shared worker: %v", err)
			}
		}
	}
	s, stop := newServer(true)
	defer stop()
	if err := s.m.SetConcurrency(true, 1); err != nil {
		t.Fatal(err)
	}
	const fixtureSecret = "r2-model-fixture-secret"
	profile := db.LLMProfile{Name: "primary", Format: "openai", Model: "at-admission",
		BaseURL: upstream.URL + "/v1", APIKey: fixtureSecret, MaxTokens: 180}
	primary, err := pg.SaveProfile(&profile)
	if err != nil {
		t.Fatal(err)
	}
	profile.ID = primary
	backup, err := pg.SaveProfile(&db.LLMProfile{Name: "backup", Format: "openai", Model: "fallback",
		BaseURL: upstream.URL + "/v1", APIKey: fixtureSecret, MaxTokens: 160})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pg.SaveSEOModelBinding(t.Context(), db.SEOModelBinding{
		Role: db.SEOPlanningRole, PrimaryProfileID: primary, BackupProfileIDs: []int64{backup},
	}); err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	request := func(h http.Handler, method, path, body, idempotency string, auth bool, expected int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if auth {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		if idempotency != "" {
			r.Header.Set("Idempotency-Key", idempotency)
		}
		response := httptest.NewRecorder()
		h.ServeHTTP(response, r)
		if response.Code != expected || strings.Contains(response.Body.String(), fixtureSecret) {
			t.Fatalf("%s %s returned %d, wanted %d", method, path, response.Code, expected)
		}
		return response
	}
	const taskRoute = "/api/seo/v1/tasks"
	const sitesRoute = "/api/seo/v1/sites"
	request(handler, http.MethodPost, taskRoute, "{}", "requires-auth", false, http.StatusUnauthorized)
	for _, site := range []string{"alpha", "beta", "gamma"} {
		body := fmt.Sprintf(`{"id":%q,"name":%q,"origin":"https://%s.example","pages":["/","/news"]}`, site, site, site)
		request(handler, http.MethodPost, sitesRoute, body, "", true, http.StatusCreated)
	}
	large := db.SEOSite{ID: "catalog", Name: "Catalog", Origin: "https://catalog.example", Pages: []string{"/"}}
	for i := 1; i < 512; i++ {
		large.Pages = append(large.Pages, fmt.Sprintf("/%03d-%s", i, strings.Repeat("x", 156)))
	}
	largeJSON, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	request(handler, http.MethodPost, sitesRoute, string(largeJSON), "", true, http.StatusCreated)
	tooManyPaths, err := json.Marshal(db.SEOTaskRequest{SiteID: large.ID, Goal: "Check catalog", Paths: large.Pages[:13]})
	if err != nil {
		t.Fatal(err)
	}
	request(handler, http.MethodPost, taskRoute, string(tooManyPaths), "catalog-task-scope", true, http.StatusBadRequest)
	decodeTask := func(response *httptest.ResponseRecorder) db.SEOSharedTask {
		t.Helper()
		var task db.SEOSharedTask
		if err := json.Unmarshal(response.Body.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		return task
	}
	submit := func(site, key string) db.SEOSharedTask {
		t.Helper()
		body := fmt.Sprintf(`{"site_id":%q,"goal":"Improve on-page SEO","paths":["/news"]}`, site)
		return decodeTask(request(handler, http.MethodPost, taskRoute, body, key, true, http.StatusAccepted))
	}
	waitCall := func(origin, model string, maxTokens int) modelCall {
		t.Helper()
		select {
		case call := <-calls:
			if call.Details.Scope.Origin != origin || call.Model != model || call.MaxTokens != maxTokens ||
				len(call.Tools) != 0 || len(call.Details.Scope.Paths) != 1 || call.Details.Scope.Paths[0] != "/news" {
				t.Fatalf("unexpected scoped model call: %+v", call)
			}
			return call
		case <-time.After(5 * time.Second):
			t.Fatalf("no model call for %s", origin)
		}
		return modelCall{}
	}
	finished := func(siteID, id string) db.SEOSharedTask {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			task, err := pg.GetSEOSharedTask(t.Context(), siteID, id)
			if err != nil {
				t.Fatal(err)
			}
			if task.State == "completed" {
				return task
			}
			if task.State == "failed" {
				t.Fatalf("SEO worker failed: %s", task.EndReason)
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("shared worker did not settle the result")
		return db.SEOSharedTask{}
	}

	alpha := submit("alpha", "alpha-1")
	waitCall("https://alpha.example", "at-admission", 180)
	beta := submit("beta", "beta-1")
	if beta.RuntimeState != "queued" || beta.SharedTaskID == nil || beta.ModelSnapshot == nil {
		t.Fatalf("expected beta in shared FIFO: %+v", beta)
	}
	betaPath := sitesRoute + "/beta/tasks/" + beta.ID
	request(handler, http.MethodGet, sitesRoute+"/alpha/tasks/"+beta.ID, "", "", true, http.StatusNotFound)
	request(handler, http.MethodPost, sitesRoute+"/alpha/tasks/"+beta.ID+"/control", `{"action":"cancel"}`, "", true, http.StatusNotFound)
	if s.m.SetActive(i64s(*beta.SharedTaskID)) || s.m.ActiveTask() != nil || len(s.m.List()) != 0 {
		t.Fatal("SEO task became available to the legacy task view")
	}
	legacyDeleteStatus := http.StatusNotFound
	if product {
		legacyDeleteStatus = http.StatusGone
	}
	request(handler, http.MethodDelete, "/api/tasks/"+i64s(*beta.SharedTaskID), "", "", true, legacyDeleteStatus)
	paused := decodeTask(request(handler, http.MethodPost, betaPath+"/control", `{"action":"pause"}`, "", true, http.StatusOK))
	if paused.RuntimeState != "paused" {
		t.Fatalf("pause did not persist: %+v", paused)
	}
	if replay := submit("beta", "beta-1"); replay.ID != beta.ID {
		t.Fatal("paused task was duplicated by replay")
	}
	request(handler, http.MethodPost, taskRoute, `{"site_id":"beta","goal":"Another task"}`, "new-on-beta", true, http.StatusConflict)
	request(handler, http.MethodPost, taskRoute, `{"site_id":"gamma","goal":"Other paths","paths":["/not-registered"]}`, "bad-path", true, http.StatusBadRequest)
	profile.Model = "edited-after-admission"
	if _, err := pg.SaveProfile(&profile); err != nil {
		t.Fatal(err)
	}
	resumed := decodeTask(request(handler, http.MethodPost, betaPath+"/control", `{"action":"resume"}`, "", true, http.StatusOK))
	if resumed.RuntimeState != "queued" {
		t.Fatalf("resume bypassed the shared FIFO: %+v", resumed)
	}
	cancelled := decodeTask(request(handler, http.MethodPost, sitesRoute+"/alpha/tasks/"+alpha.ID+"/control", `{"action":"cancel"}`, "", true, http.StatusOK))
	if cancelled.State != "failed" || cancelled.EndReason != "cancelled" {
		t.Fatalf("cancel did not settle the active task: %+v", cancelled)
	}
	select {
	case <-firstCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not reach the running model request")
	}
	waitCall("https://beta.example", "at-admission", 180)
	done := finished("beta", beta.ID)
	if done.DispatchedProfile == nil || *done.DispatchedProfile != beta.ModelSnapshot.Candidates[0].SEOProfileRef ||
		!strings.Contains(string(done.Record), "Improve the headings") {
		t.Fatalf("worker did not persist the frozen Profile result: %+v", done)
	}

	// Simulate a process stop after the database commit and before the manager
	// saw the task. The restored queue is the only source of admission.
	if product {
		if _, err := pg.Exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record) VALUES
('gamma-approved','gamma','https://gamma.example/news',now(),now(),'{}'),
('gamma-other','gamma','https://gamma.example/other',now(),now(),'{}'),
('other-site','beta','https://gamma.example/news',now(),now(),'{}');
INSERT INTO seo.page_versions(id,site_id,page_id,created_at,record) VALUES
('frozen-version','gamma','gamma-approved',now()-interval '1 minute','{}'),
('later-version','gamma','gamma-approved',now()+interval '1 day','{}'),
('other-path-version','gamma','gamma-other',now()-interval '1 minute','{}'),
('other-site-version','beta','other-site',now()-interval '1 minute','{}');`); err != nil {
			t.Fatal(err)
		}
	}
	gamma, pending, err := pg.CreateSEOSharedTask(t.Context(),
		db.SEOTaskRequest{SiteID: "gamma", Goal: "Improve on-page SEO", Paths: []string{"/news"}}, "gamma-1")
	if err != nil || pending == nil {
		t.Fatalf("create pending task: %+v, %v", pending, err)
	}
	if err := pg.RevokeSEOProfile(t.Context(), primary); err != nil {
		t.Fatal(err)
	}
	stop()

	disabled, stopDisabled := newServer(false)
	defer stopDisabled()
	disabled.restoreTaskRuntimes()
	disabled.reconcileConcurrency()
	disabledReadStatus := http.StatusNotFound
	if product {
		disabledReadStatus = http.StatusOK
	}
	inactive := request(disabled.Handler(), http.MethodGet, sitesRoute+"/gamma/tasks/"+gamma, "", "", true, disabledReadStatus)
	if product && !decodeTask(inactive).ReadOnly {
		t.Fatal("a stopped runtime exposed a writable task")
	}
	if stored, err := pg.GetTask(pending.ID); err != nil || stored == nil || !stored.Queued || disabled.engine.Started(i64s(pending.ID)) {
		t.Fatalf("disabled runtime advanced a queued task: %+v, %v", stored, err)
	}

	reloaded, stopReloaded := newServer(true)
	defer stopReloaded()
	if product {
		if err := pg.SaveSEOMCP(t.Context(), "gamma", "https://gamma.example", "seo_fixture_gamma",
			"https://gamma.example/mcp", seoMCPSummaryTool, true, nil); err != nil {
			t.Fatal(err)
		}
		connection, err := pg.SEOMCP(t.Context(), "gamma", seoMCPSummaryTool, false)
		if err != nil || connection == nil {
			t.Fatalf("load scoped MCP fixture: %v", err)
		}
		if err := pg.SaveSEOMCPDiscovery(t.Context(), connection, []db.MCPTool{{Name: seoMCPToolName(connection.Name)}}, ""); err != nil {
			t.Fatal(err)
		}
		reloaded.engine.seoRegistry.connect = func(_ context.Context, m *db.MCPServer) (mcpClient, error) {
			if m.ID != connection.ID {
				return nil, fmt.Errorf("shared worker used a different site's MCP")
			}
			return &seoMCPFixture{name: m.Name, site: "gamma"}, nil
		}
	}
	reloaded.restoreTaskRuntimes()
	reloaded.reconcileConcurrency()
	call := waitCall("https://gamma.example", "fallback", 160)
	restored := finished("gamma", gamma)
	if restored.DispatchedProfile == nil || restored.DispatchedProfile.ProfileID != backup {
		t.Fatalf("restored task did not use the frozen backup: %+v", restored)
	}
	if product {
		var tools, skills int
		err := pg.QueryRow(`SELECT (SELECT count(*) FROM tool_usage WHERE task_id=$1 AND agent_key=$2),
(SELECT count(*) FROM skill_usage WHERE task_id=$1 AND agent_key=$2 AND skill=$3 AND found)`,
			pending.ID, db.SEOPlanningRole, seoPlanningSkill).Scan(&tools, &skills)
		if err != nil || tools != 3 || skills != 1 {
			t.Fatalf("planner did not invoke its shared registry resources: tools=%d skills=%d (%v)", tools, skills, err)
		}
		var pages []db.SEOPageEvidence
		var summary seoMCPSummary
		if err := json.Unmarshal(call.Evidence.Pages, &pages); err != nil || len(pages) != 1 || pages[0].VersionID != "frozen-version" {
			t.Fatalf("unexpected page evidence in planner request: %+v (%v)", pages, err)
		}
		if err := json.Unmarshal(call.Evidence.MCP, &summary); err != nil || summary.SiteID != "gamma" ||
			len(summary.Pages) != 1 || summary.Pages[0].Path != "/news" {
			t.Fatalf("approved MCP evidence did not reach the shared planner: %+v (%v)", summary, err)
		}
	}
	select {
	case extra := <-calls:
		t.Fatalf("unexpected additional model call: %+v", extra)
	default:
	}
}

func TestSEOPlanOutputRequiresFrozenPaths(t *testing.T) {
	scope := db.SEOTaskScope{Origin: "https://approved.example", Paths: []string{"/news"}}
	message := llm.Message{Content: []llm.ContentBlock{llm.TextBlock(`{"steps":[{"path":"/other","action":"Update"}]}`)}}
	if got := parseSEOPlan(message, scope); got != nil {
		t.Fatalf("accepted a plan against an out-of-scope page: %+v", got)
	}
}
