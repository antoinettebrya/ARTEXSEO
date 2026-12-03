package searchsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func dataForSEOFixtureClient(t *testing.T, upstream http.HandlerFunc) *DataForSEOClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		login, password, ok := req.BasicAuth()
		if !ok || login != "fixture@example.test" || password != "test-password" {
			t.Error("missing DataForSEO Basic authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		upstream(w, req)
	}))
	t.Cleanup(server.Close)
	client, err := NewDataForSEO(DataForSEOCredentials{Login: "fixture@example.test", Password: "test-password"},
		HTTPOptions{Client: server.Client(), BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestDataForSEORealEndpointContracts(t *testing.T) {
	scope := MarketScope{LocationCode: 2840, LanguageCode: "en", Device: "mobile", SearchEngine: "google"}
	var paidCalls atomic.Int32
	client := dataForSEOFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == dataForSEOVerifyPath {
			if req.Method != http.MethodGet {
				t.Errorf("verification charged a POST: %s", req.Method)
			}
			fmt.Fprint(w, `{"status_code":20000,"tasks_count":1,"tasks":[{"id":"verify","status_code":20000,"result_count":1,"result":[{"login":"fixture@example.test"}]}]}`)
			return
		}
		paidCalls.Add(1)
		var tasks []map[string]any
		if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&tasks) != nil ||
			len(tasks) != 1 || tasks[0]["language_code"] != scope.LanguageCode || tasks[0]["location_code"] != float64(scope.LocationCode) {
			t.Errorf("wrong DataForSEO request: %s %s %+v", req.Method, req.URL.Path, tasks)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		query := tasks[0]
		switch req.URL.Path {
		case keywordMetricsPath:
			if !reflect.DeepEqual(query["keywords"], []any{"indexed again", "unknown metric", "omitted metric"}) || query["device"] != nil {
				t.Errorf("wrong cross-device keyword metrics payload: %v", query)
			}
			fmt.Fprint(w, `{"status_code":20000,"cost":0.1,"tasks_count":1,"tasks":[{"id":"metrics","status_code":20000,"cost":0.075,"result_count":2,"result":[{"keyword":"indexed again","search_volume":0,"competition_index":40,"competition":"MEDIUM","cpc":1.23,"language_code":"en","location_code":2840},{"keyword":"unknown metric","search_volume":null,"competition_index":null,"cpc":null}]}]}`)
		case organicSERPPath:
			if query["keyword"] != "indexed again" || query["device"] != "mobile" || query["depth"] != float64(10) {
				t.Errorf("wrong bounded organic SERP payload: %v", query)
			}
			fmt.Fprint(w, `{"status_code":20000,"tasks":[{"id":"serp","status_code":20000,"result_count":1,"result":[{"keyword":"indexed again","type":"organic","location_code":2840,"language_code":"en","items":[{"type":"paid","rank_absolute":1},{"type":"organic","rank_absolute":2,"domain":"sample.test","title":" Search result  one ","url":"https://sample.test/topics?source=fixture"}]}]}]}`)
		case keywordSuggestPath:
			if query["keyword"] != "indexing" || query["limit"] != float64(keywordSuggestLimit) || query["device"] != nil {
				t.Errorf("wrong bounded discovery payload: %v", query)
			}
			fmt.Fprint(w, `{"status_code":20000,"tasks":[{"id":"suggestions","status_code":20000,"cost":0,"result":[{"seed_keyword":"indexing","location_code":2840,"language_code":"en","items":[{"keyword":"website indexing guide","location_code":2840,"language_code":"en","keyword_info":{"search_volume":200,"competition":0.4,"competition_level":"MEDIUM","cpc":1.3}}]}]}]}`)
		default:
			t.Errorf("unsupported DataForSEO URL: %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	if err := client.Verify(t.Context()); err != nil {
		t.Fatal(err)
	}
	metrics, err := client.KeywordMetrics(t.Context(), scope, []string{" Indexed   Again  ", "unknown metric", "omitted metric", "INDEXED AGAIN"})
	if err != nil || metrics.CostMicros == nil || *metrics.CostMicros != 75000 || metrics.State != "ready" ||
		metrics.Scope != scope || metrics.AggregationDevice != "all" || len(metrics.Keywords) != 2 ||
		metrics.ObservedAt.IsZero() || metrics.Keywords[0].SearchVolume == nil || *metrics.Keywords[0].SearchVolume != 0 ||
		metrics.Keywords[1].SearchVolume != nil || !slices.Equal(metrics.MissingKeywords, []string{"omitted metric"}) ||
		metrics.Keywords[0].Competition == nil || *metrics.Keywords[0].Competition != 0.4 {
		t.Fatalf("unexpected keyword metrics: %+v %v", metrics, err)
	}
	serp, err := client.OrganicSERP(t.Context(), scope, "Indexed again")
	if err != nil || serp.State != "ready" || serp.CostMicros != nil || serp.AggregationDevice != "mobile" ||
		serp.SERPCounts["paid"] != 1 || len(serp.SERP) != 1 || serp.SERP[0].Rank != 2 ||
		serp.SERP[0].Domain != "sample.test" || serp.SERP[0].Title != "Search result one" {
		t.Fatalf("unexpected SERP: %+v %v", serp, err)
	}
	suggestions, err := client.KeywordSuggestions(t.Context(), scope, "indexing")
	if err != nil || suggestions.State != "ready" || suggestions.AggregationDevice != "all" ||
		suggestions.CostMicros == nil || *suggestions.CostMicros != 0 || len(suggestions.Keywords) != 1 ||
		suggestions.Keywords[0].Keyword != "website indexing guide" || paidCalls.Load() != 3 {
		t.Fatalf("unexpected suggestions: %+v %v (calls=%d)", suggestions, err, paidCalls.Load())
	}
}

func TestDataForSEOHTTPAndTaskOutcomes(t *testing.T) {
	const providerHint = "test-password is confidential"
	for _, tc := range []struct {
		name      string
		httpCode  int
		task      int
		costJSON  string
		code      string
		retryable bool
		unknown   bool
	}{
		{name: "HTTP throttled", httpCode: 429, code: "dataforseo_rate_limited", retryable: true},
		{name: "ambiguous paid 502", httpCode: 502, code: "dataforseo_delivery_unknown", unknown: true},
		{name: "bad payment", httpCode: 402, code: "dataforseo_quota_exceeded"},
		{name: "valid empty", task: 40102},
		{name: "partial billed", task: 40106, costJSON: `,"cost":0.002`, code: "dataforseo_partial_result"},
		{name: "provider task throttled", task: 40202, code: "dataforseo_rate_limited", retryable: true},
		{name: "provider task denied", task: 40100, code: "dataforseo_access_denied"},
		{name: "unavailable confirmed free", task: 50301, costJSON: `,"cost":0`, code: "dataforseo_task_unavailable", retryable: true},
		{name: "unavailable unknown billing", task: 50301, code: "dataforseo_task_unavailable"},
		{name: "task still in progress", task: 40602, code: "dataforseo_delivery_unknown", unknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := dataForSEOFixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.httpCode != 0 {
					http.Error(w, providerHint, tc.httpCode)
					return
				}
				fmt.Fprintf(w, `{"status_code":20000,"tasks_error":1,"tasks":[{"id":"paid-task","status_code":%d,"status_message":%q%s,"result":null}]}`,
					tc.task, providerHint, tc.costJSON)
			})
			result, err := client.OrganicSERP(t.Context(), MarketScope{LocationCode: 2840, LanguageCode: "en", Device: "desktop", SearchEngine: "google"}, "role")
			if calls.Load() != 1 {
				t.Fatalf("paid request was resent: %d", calls.Load())
			}
			if tc.code == "" {
				if err != nil || result.State != "empty" || result.CostMicros != nil || result.TaskStatus != tc.task {
					t.Fatalf("documented empty outcome was not archived as empty: %+v %v", result, err)
				}
				return
			}
			var failure *ProviderError
			if !errors.As(err, &failure) || failure.Code != tc.code || failure.TaskStatus != tc.task ||
				failure.Retryable != tc.retryable || failure.Unknown != tc.unknown || strings.Contains(err.Error(), providerHint) {
				t.Fatalf("wrong provider error: %+v, %v", failure, err)
			}
			if tc.task == 40106 && (failure.TaskID != "paid-task" || failure.CostMicros == nil || *failure.CostMicros != 2000) {
				t.Fatalf("partial paid task receipt was lost: %+v", failure)
			}
		})
	}
}

func TestProviderRedirectDoesNotForwardAuthorization(t *testing.T) {
	var redirected atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(other.Close)
	client := dataForSEOFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, other.URL, http.StatusTemporaryRedirect)
	})
	if err := client.Verify(t.Context()); err == nil || redirected.Load() != 0 {
		t.Fatalf("provider credential crossed a redirect: calls=%d err=%v", redirected.Load(), err)
	}
}
