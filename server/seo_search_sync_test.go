package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/searchsync"
	"github.com/Autumn-27/norma/llm"
	"github.com/google/uuid"
)

func TestSEOSearchGSCVerifiesAndCollectsOnlyPropertyIntersection(t *testing.T) {
	const origin, target, day = "https://image.example", "/docs/article", "2025-01-01"
	site := db.SEOSite{ID: "gsc-prefix", Name: "Scope", Origin: origin, Language: "zh-cn",
		Pages: []string{"/", "/docs", "/docs-private/article", target}}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, target)
	var requests, scoped atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		requests.Add(1)
		if req.URL.Path == "/oauth" {
			fmt.Fprint(w, `{"access_token":"fixture","token_type":"Bearer"}`)
			return
		}
		if req.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("Google authorization missing")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if req.Method == http.MethodGet && req.URL.Path == "/webmasters/v3/sites/"+origin+"/docs/" {
			fmt.Fprintf(w, `{"siteUrl":%q,"permissionLevel":"siteFullUser"}`, origin+"/docs/")
			return
		}
		var query struct {
			Dimensions []string `json:"dimensions"`
			Filters    []struct {
				Filters []struct {
					Expression string `json:"expression"`
				} `json:"filters"`
			} `json:"dimensionFilterGroups"`
		}
		if req.Method != http.MethodPost || req.URL.Path != "/webmasters/v3/sites/"+origin+"/docs//searchAnalytics/query" ||
			json.NewDecoder(req.Body).Decode(&query) != nil {
			t.Errorf("unexpected Search Analytics request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if slices.Equal(query.Dimensions, []string{"date"}) {
			fmt.Fprintf(w, `{"responseAggregationType":"byProperty","rows":[{"keys":[%q]}]}`, day)
			return
		}
		scoped.Add(1)
		if len(query.Filters) != 1 || len(query.Filters[0].Filters) != 1 {
			t.Error("request did not narrow the page filter")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pattern, err := regexp.Compile(query.Filters[0].Filters[0].Expression)
		if err != nil || !pattern.MatchString(origin+target) || pattern.MatchString(origin+"/docs/extra") ||
			pattern.MatchString(origin+"/") || pattern.MatchString(origin+"/docs") || pattern.MatchString(origin+"/docs-private/article") {
			t.Errorf("incorrect intersection expression: %q", query.Filters[0].Filters[0].Expression)
		}
		if slices.Equal(query.Dimensions, []string{"page"}) {
			fmt.Fprintf(w, `{"responseAggregationType":"byPage","rows":[{"keys":[%q],"clicks":2,"impressions":7,"position":3}]}`, origin+target)
			return
		}
		fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[]}`)
	}))
	defer provider.Close()
	f.s.seoSearchClients.GSC = searchsync.HTTPOptions{BaseURL: provider.URL, TokenURL: provider.URL + "/oauth", Client: provider.Client()}
	base := f.autonomous() + "/search-sources"
	change := db.SEOSearchSourceChange{Enabled: true, IntervalHours: 24,
		Settings:    db.SEOSearchSettings{Property: origin + "/docs/", Automatic: true},
		Credentials: &db.SEOSearchCredentials{ClientID: "fixture", ClientSecret: "fixture", RefreshToken: "fixture"}}
	f.call(http.MethodPut, base+"/gsc", change, "", http.StatusOK)
	synchronize := func() db.SEOSharedTask {
		t.Helper()
		var body struct {
			ID string `json:"id"`
		}
		reply := f.call(http.MethodPost, base+"/sync", db.SEOSearchTrigger{Source: "gsc", StartDate: day, EndDate: day},
			uuid.NewString(), http.StatusAccepted)
		if err := json.Unmarshal(reply, &body); err != nil {
			t.Fatal(err)
		}
		return f.terminal(body.ID)
	}
	completed := synchronize()
	evidence, err := f.pg.FrozenSEOSearchEvidence(t.Context(), site.ID, completed.ID)
	if err != nil || completed.State != "completed" || len(evidence) != 1 || evidence[0].Status != "ready" ||
		!slices.Equal(evidence[0].Paths, []string{target}) || scoped.Load() != 2 {
		t.Fatalf("unexpected mixed scope evidence: state=%s end=%s evidence=%+v err=%v", completed.State, completed.EndReason, evidence, err)
	}
	calls := requests.Load()
	change.ExpectedRevision, change.Credentials, change.Settings.Property = 1, nil, origin+"/uncovered/"
	f.call(http.MethodPut, base+"/gsc", change, "", http.StatusOK)
	disjoint := synchronize()
	var state, reason string
	err = f.pg.QueryRowContext(t.Context(), `SELECT state,reason FROM seo.search_sync_attempts WHERE (site_id,task_id)=($1,$2)`,
		site.ID, disjoint.ID).Scan(&state, &reason)
	if err != nil || state != "failed" || reason != searchsync.GSCNoPathCoverage || requests.Load() != calls {
		t.Fatalf("empty intersection was not recorded without contacting the provider: state=%s reason=%s calls=%d/%d err=%v",
			state, reason, requests.Load(), calls, err)
	}
	var archiveCount int
	err = f.pg.QueryRowContext(t.Context(), `SELECT count(*) FROM seo.search_archive_versions WHERE site_id=$1 AND revision=2`,
		site.ID).Scan(&archiveCount)
	if err != nil || archiveCount != 0 {
		t.Fatalf("empty intersection was incorrectly archived as data: count=%d err=%v", archiveCount, err)
	}
}

func TestSEOSearchPreparationFreezesLiveEvidence(t *testing.T) {
	f := newSEOImageWorkflowTest(t, seoImageWorkflowCase{count: 0})
	var calls, verify, sawEvidence atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, password, ok := r.BasicAuth()
		if !ok || login != "market-fixture@example.test" || password != "fixture-search-secret" {
			t.Errorf("provider did not receive the configured authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v3/appendix/user_data" && r.Method == http.MethodGet {
			verify.Add(1)
			fmt.Fprint(w, `{"status_code":20000,"tasks_count":1,"tasks":[{"id":"verified","status_code":20000,"result_count":1,"result":[{"login":"market-fixture@example.test"}]}]}`)
			return
		}
		if r.URL.Path != "/v3/dataforseo_labs/google/keyword_suggestions/live" || r.Method != http.MethodPost {
			t.Errorf("unplanned provider call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input []map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input) != 1 || input[0]["keyword"] != "indexing" {
			t.Errorf("provider input did not match the frozen seed")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls.Add(1)
		fmt.Fprint(w, `{"status_code":20000,"tasks":[{"id":"lookup-1","status_code":20000,"cost":0.025,"result":[{"seed_keyword":"indexing","location_code":2840,"language_code":"en","items":[{"keyword":"website indexing guide","location_code":2840,"language_code":"en","keyword_info":{"search_volume":200}}]}]}]}`)
	}))
	defer provider.Close()
	f.s.seoSearchClients.Market = searchsync.HTTPOptions{BaseURL: provider.URL, Client: provider.Client()}
	base := f.autonomous() + "/search-sources"
	settings := db.SEOSearchSourceChange{Enabled: true, IntervalHours: 24,
		Settings:    db.SEOSearchSettings{LocationCode: 2840, LanguageCode: "en", Device: "desktop", Seeds: []string{"indexing"}},
		Credentials: &db.SEOSearchCredentials{Login: "market-fixture@example.test", Password: "fixture-search-secret"}}
	reply := f.call(http.MethodPut, base+"/market", settings, "", http.StatusOK)
	if strings.Contains(string(reply), "fixture-search-secret") || strings.Contains(string(reply), "market-fixture@example.test") ||
		!strings.Contains(string(reply), `"status":"unverified"`) {
		t.Fatal("saving credentials leaked the secret or claimed remote verification")
	}
	registryProvider := f.s.engine.seoPlanProvider
	f.s.engine.seoPlanProvider = func(ref db.SEOProfileRef, profile *db.LLMProfile) (llm.Provider, error) {
		model, err := registryProvider(ref, profile)
		if err != nil || ref.ProfileID != f.profiles[db.SEOMasterRole] {
			return model, err
		}
		original := model.(seoWorkflowFixtureProvider)
		return seoWorkflowFixtureProvider{complete: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			for _, message := range req.Messages {
				if message.Role != llm.RoleUser {
					continue
				}
				var payload db.SEOWorkflowInput
				if err := json.Unmarshal([]byte(message.Text()), &payload); err != nil {
					continue
				}
				for _, version := range payload.Search {
					if version.Source == "market" && version.Revision == 1 && version.Status == "ready" &&
						version.ID != "" && strings.Contains(string(version.Data), "website indexing guide") && len(payload.Scope.Paths) > 0 {
						sawEvidence.Add(1)
					}
				}
			}
			return original.complete(ctx, req)
		}}, nil
	}
	id := f.submit(0)
	f.assertApproval(f.terminal(id), 0)
	if sawEvidence.Load() != 1 || calls.Load() != 1 || verify.Load() != 1 {
		t.Fatalf("expected fresh evidence in the actual Master request, requests=%d verify=%d model=%d",
			calls.Load(), verify.Load(), sawEvidence.Load())
	}
	archives, err := f.pg.FrozenSEOSearchEvidence(t.Context(), f.site.ID, id)
	if err != nil || len(archives) != 1 || archives[0].CapturedAt == nil || !archives[0].CapturedAt.After(f.status(id).CreatedAt) {
		t.Fatalf("task did not freeze the post-creation successful archive: %+v %v", archives, err)
	}
	originalVersion := archives[0].VersionID
	syncAgain := func() string {
		t.Helper()
		var result struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(f.call(http.MethodPost, base+"/sync", db.SEOSearchTrigger{Source: "market"},
			uuid.NewString(), http.StatusAccepted), &result); err != nil {
			t.Fatal(err)
		}
		if task := f.terminal(result.ID); task.State != "completed" {
			t.Fatalf("shared sync stage failed: %s", task.EndReason)
		}
		return result.ID
	}
	again := syncAgain()
	reused, err := f.pg.FrozenSEOSearchEvidence(t.Context(), f.site.ID, again)
	if err != nil || len(reused) != 1 || reused[0].VersionID != originalVersion || calls.Load() != 1 {
		t.Fatalf("a fresh exact range was fetched again or selected incorrectly: %+v %v", reused, err)
	}
	settings.ExpectedRevision, settings.Credentials = 1, nil
	f.call(http.MethodPut, base+"/market", settings, "", http.StatusOK)
	newTask := syncAgain()
	final, err := f.pg.FrozenSEOSearchEvidence(t.Context(), f.site.ID, newTask)
	if err != nil || len(final) != 1 || final[0].VersionID == originalVersion || calls.Load() != 2 {
		t.Fatalf("a new source revision did not select current verified evidence: %+v %v", final, err)
	}
	old, err := f.pg.FrozenSEOSearchEvidence(t.Context(), f.site.ID, id)
	if err != nil || len(old) != 1 || old[0].VersionID != originalVersion {
		t.Fatalf("new sync changed the previous frozen selection: %+v %v", old, err)
	}
	var attemptTime time.Time
	var cost int64
	if err := f.pg.QueryRowContext(t.Context(), `SELECT started_at,cost_micro_usd FROM seo.search_sync_attempts
 WHERE (site_id,id)=($1,$2)`, f.site.ID, originalVersion).Scan(&attemptTime, &cost); err != nil || attemptTime.IsZero() || cost != 25000 {
		t.Fatalf("provider receipt did not preserve the quoted fee: %v", err)
	}
}
