package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func TestSEOProductKeepsLegacyTaskHistoryReadOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ARTEX_PG_DSN", seoRuntimeTestDSN(t))
	t.Setenv("ARTEX_CONFIG", filepath.Join(dir, "config.json"))
	t.Setenv("ARTEX_JWT_KEY_DIR", filepath.Join(dir, "keys"))
	t.Setenv("ARTEX_SEO_SHARED_TASKS", "0")

	m, err := NewSEOManager(dir)
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	defer m.Close()
	pg := m.PG()

	var agents, legacyBrowser, securityRules int
	err = pg.QueryRow(`SELECT (SELECT count(*) FROM agents),
       (SELECT count(*) FROM mcp_servers WHERE name='browser'),
       (SELECT count(*) FROM intercept_rules)`).Scan(&agents, &legacyBrowser, &securityRules)
	if err != nil || agents != 0 || legacyBrowser != 0 || securityRules == 0 {
		t.Fatalf("SEO initialization loaded legacy defaults or missed security rules: agents=%d browser=%d rules=%d (%v)",
			agents, legacyBrowser, securityRules, err)
	}
	if _, err := pg.Exec(`INSERT INTO agents(key,name,role,enabled) VALUES ('history_fixture','Historical role','assistant',true)`); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetSetting(authPassKey, "fixture-password-hash"); err != nil {
		t.Fatal(err)
	}
	profileID, err := pg.SaveProfile(&db.LLMProfile{Name: "retained profile", Format: "openai",
		Model: "fixture", BaseURL: "https://models.example.invalid/v1", APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.SetActiveProfile(profileID); err != nil {
		t.Fatal(err)
	}
	retainedProfileID, err := pg.SaveProfile(&db.LLMProfile{Name: "historically referenced profile",
		Format: "openai", Model: "fixture", BaseURL: "https://models.example.invalid/v1", APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	running, err := pg.CreateTask("Historical in-flight task", "Retained goal", &retainedProfileID, 600, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.SetStatus(running.ID, "running"); err != nil {
		t.Fatal(err)
	}
	store := pg.Exploration(running.ExplorationID)
	intent, err := store.AddIntent(map[string]any{"summary": "retained intent"}, 50, nil, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimIntentToken(intent, "historical-worker")
	if err != nil || claim == "" {
		t.Fatalf("seed retained claim: %q, %v", claim, err)
	}
	queued, err := pg.CreateTask("Historical queued task", "Retained goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.Enqueue(queued.ID, "bootstrap"); err != nil {
		t.Fatal(err)
	}
	archived, err := pg.CreateTask("Historical archive", "Retained goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.SetStatus(archived.ID, "done"); err != nil {
		t.Fatal(err)
	}
	archive, err := pg.QueueTaskArchive(archived.ID)
	if err != nil {
		t.Fatal(err)
	}
	before := make(map[int64]*db.Task)
	for _, id := range []int64{running.ID, queued.ID, archived.ID} {
		before[id], err = pg.GetTask(id)
		if err != nil || before[id] == nil {
			t.Fatalf("load fixture task %d: %v", id, err)
		}
	}

	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	m, err = NewSEOManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	pg = m.PG()
	ctx, cancel := context.WithCancel(context.Background())
	s := New(ctx, m, dir, dir, filepath.Join(dir, "keys"))
	defer func() {
		cancel()
		wait, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := s.Wait(wait); err != nil {
			t.Errorf("stop SEO server: %v", err)
		}
	}()
	if m.Traffic() != nil || m.Enrich() != nil || s.engine.resolve != nil || s.chatAgentRef() != nil ||
		s.chatBridges != nil || s.archiveStore != nil || s.side != nil || !s.engine.Ready() {
		t.Fatal("SEO startup activated retired services or omitted shared LLM readiness")
	}

	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	request := func(method, path, body string, auth bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != want || strings.Contains(res.Body.String(), "fixture-key") {
			t.Fatalf("%s %s = %d, want %d", method, path, res.Code, want)
		}
		return res
	}
	taskURL := "/api/tasks/" + i64s(running.ID)
	archiveURL := "/api/task-archives/" + i64s(archive.ID)
	request(http.MethodGet, taskURL, "", false, http.StatusUnauthorized)
	request(http.MethodGet, archiveURL, "", false, http.StatusUnauthorized)
	request(http.MethodPost, taskURL+"/control", `{"action":"resume"}`, false, http.StatusUnauthorized)
	for _, path := range []string{"/api/tasks", "/api/%74asks", "/api/active",
		taskURL + "/control", taskURL + "/intents/" + i64s(intent) + "/rerun",
		archiveURL + "/restore", "/api/task-archives/restore/batch", "/api/chat",
		"/api/tools/custom/test", "/api/mcp/1/refresh", "/api/agents/history_fixture/triggers"} {
		request(http.MethodPost, path, "{}", true, http.StatusGone)
	}
	request(http.MethodDelete, taskURL, "", true, http.StatusGone)
	request(http.MethodPost, "/api/seo/v1/tasks", "{}", true, http.StatusNotFound)
	request(http.MethodGet, "/api/llm/profiles", "", true, http.StatusOK)
	request(http.MethodGet, "/api/llm/pool", "", true, http.StatusOK)
	request(http.MethodGet, "/api/seo/v1/model-bindings", "", true, http.StatusOK)
	request(http.MethodDelete, "/api/llm/profiles/"+i64s(retainedProfileID), "", true, http.StatusConflict)
	request(http.MethodPut, "/api/settings", `{"llm_pool_enabled":true,"traffic_capture":true}`, true, http.StatusGone)
	if m.LLMPoolEnabled() {
		t.Fatal("rejected settings request updated the model pool")
	}
	request(http.MethodPut, "/api/settings", `{"llm_pool_enabled":true}`, true, http.StatusOK)
	if !m.LLMPoolEnabled() {
		t.Fatal("shared model pool could not be configured")
	}

	var detail TaskDTO
	res := request(http.MethodGet, taskURL, "", true, http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil || !detail.ReadOnly || detail.Status != "running" {
		t.Fatalf("historical detail changed its persisted status: %+v, %v", detail, err)
	}
	var list struct {
		Tasks  []TaskDTO `json:"tasks"`
		Active string    `json:"active"`
	}
	res = request(http.MethodGet, "/api/tasks", "", true, http.StatusOK)
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || list.Active != "" || len(list.Tasks) != len(before) {
		t.Fatalf("historical task list: %+v, %v", list, err)
	}
	for _, task := range list.Tasks {
		if !task.ReadOnly {
			t.Fatalf("historical task %s was marked writable", task.ID)
		}
	}
	request(http.MethodGet, archiveURL, "", true, http.StatusOK)
	request(http.MethodGet, "/api/exploration/intents?task="+i64s(running.ID), "", true, http.StatusOK)

	if _, err := m.CreateTaskWithOptions("Old task", "", db.TaskCreateOptions{}); !errors.Is(err, errLegacyTaskReadOnly) {
		t.Fatalf("manager accepted legacy task creation: %v", err)
	}
	task, ok := m.Task(i64s(running.ID))
	if !ok {
		t.Fatal("historical task missing after restart")
	}
	if _, err := s.admitTask(task, "resume"); !errors.Is(err, errLegacyTaskReadOnly) {
		t.Fatalf("legacy task admission: %v", err)
	}
	if _, err := s.applyTaskControl(task, "pause"); !errors.Is(err, errLegacyTaskReadOnly) {
		t.Fatalf("legacy task control: %v", err)
	}
	s.engine.Run(ctx, task)
	s.engine.startDeadlineCoordinator(ctx, task)
	_, hasDeadline := s.engine.coordStarted.Load(task.ID)
	if m.SetActive(task.ID) || s.engine.Started(task.ID) || hasDeadline || s.engine.beginTaskOperation(task.ID) {
		t.Fatal("legacy task reached an active engine entry point")
	}
	for _, limited := range []bool{false, true} {
		if err := m.SetConcurrency(limited, 1); err != nil {
			t.Fatal(err)
		}
		s.reconcileConcurrency()
		if s.runningTaskCount("") != 0 {
			t.Fatal("historical tasks occupied a concurrency slot")
		}
	}
	for id, want := range before {
		got, err := pg.GetTask(id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("historical task %d changed: got %+v, want %+v (%v)", id, got, want, err)
		}
	}
	var state, owner, afterClaim string
	err = pg.QueryRow(`SELECT state,owner,unclaim_token FROM exploration_nodes WHERE id=$1`, intent).Scan(&state, &owner, &afterClaim)
	if err != nil || state != "running" || owner != "historical-worker" || afterClaim != claim {
		t.Fatalf("historical intent lease changed: state=%s owner=%s (%v)", state, owner, err)
	}
	afterArchive, err := pg.GetTaskArchive(archive.ID)
	if err != nil || afterArchive == nil || afterArchive.State != archive.State || !afterArchive.UpdatedAt.Equal(archive.UpdatedAt) {
		t.Fatalf("historical archive was picked up by a worker: %+v (%v)", afterArchive, err)
	}
	retainedAgent, err := pg.GetAgentByKey("history_fixture")
	if err != nil || retainedAgent == nil || !retainedAgent.Enabled {
		t.Fatalf("historical registration row was altered: %+v (%v)", retainedAgent, err)
	}
}
