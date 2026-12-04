package searchsync

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func sendSearchFixture(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("write provider response: %v", err)
	}
}

func gscFixtureClient(t *testing.T, upstream http.HandlerFunc, size int) *GSCClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/oauth" {
			if req.Method != http.MethodPost || req.ParseForm() != nil ||
				req.PostForm.Get("grant_type") != "refresh_token" || req.PostForm.Get("refresh_token") != "test-refresh" ||
				req.PostForm.Get("client_id") != "test-client" || req.PostForm.Get("client_secret") != "test-secret" {
				t.Errorf("wrong Google OAuth request")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			sendSearchFixture(t, w, map[string]any{"access_token": "test-bearer", "token_type": "Bearer"})
			return
		}
		if req.Header.Get("Authorization") != "Bearer test-bearer" {
			t.Errorf("wrong Search Console authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		upstream(w, req)
	}))
	t.Cleanup(server.Close)
	client, err := NewGSC(GSCCredentials{ClientID: "test-client", ClientSecret: "test-secret", RefreshToken: "test-refresh"},
		HTTPOptions{Client: server.Client(), BaseURL: server.URL, TokenURL: server.URL + "/oauth", PageSize: size})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestGSCOAuthClassifiesRefreshFailuresWithoutForwardingProviderData(t *testing.T) {
	const (
		origin  = "https://tenant.example.test"
		client  = "fixture-client"
		secret  = "fixture-secret-+%&"
		refresh = "fixture-refresh-+/=&"
	)
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		code      string
		retryable bool
	}{
		{"refresh rejected", 400, `{"error":"invalid_grant","error_description":"reflected fixture-refresh-+/=&"}`, "gsc_oauth_invalid_grant", false},
		{"client rejected with bad request", 400, `{"error":"invalid_client","error_description":"reflected fixture-secret-+%&"}`, "gsc_oauth_invalid_client", false},
		{"client rejected with unauthorized", 401, `{"error":"invalid_client"}`, "gsc_oauth_invalid_client", false},
		{"client removed", 400, `{"error":"deleted_client"}`, "gsc_oauth_invalid_client", false},
		{"scope rejected", 400, `{"error":"invalid_scope"}`, "gsc_oauth_invalid_scope", false},
		{"organization policy", 403, `{"error":"admin_policy_enforced"}`, "gsc_oauth_policy_denied", false},
		{"session policy", 400, `{"error":"invalid_grant","error_subtype":"invalid_rapt"}`, "gsc_oauth_policy_denied", false},
		{"invalid request", 400, `{"error":"invalid_request"}`, "gsc_oauth_invalid_request", false},
		{"unknown identifier", 400, `{"error":"fixture-refresh-+/=&","error_subtype":"invalid_rapt"}`, "gsc_oauth_http_rejected", false},
		{"non JSON denial", 403, `<html>fixture-secret-+%&</html>`, "gsc_oauth_access_denied", false},
		{"oversized JSON", 400, `{"error":"invalid_grant","error_description":"` + strings.Repeat("x", gscOAuthFailureLimit) + `"}`, "gsc_oauth_http_rejected", false},
		{"rate limited", 429, `{"error":"invalid_grant"}`, "gsc_oauth_rate_limited", true},
		{"request timeout", 408, `{"error":"invalid_grant"}`, "gsc_oauth_unavailable", true},
		{"provider unavailable", 503, `{"error":"invalid_grant"}`, "gsc_oauth_unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refreshCalls, resourceCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/oauth" {
					resourceCalls.Add(1)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				refreshCalls.Add(1)
				if req.Method != http.MethodPost || req.URL.RawQuery != "" || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
					req.ParseForm() != nil || req.PostForm.Get("grant_type") != "refresh_token" || req.PostForm.Get("client_id") != client ||
					req.PostForm.Get("client_secret") != secret || req.PostForm.Get("refresh_token") != refresh {
					t.Error("misencoded OAuth refresh request")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()
			c, err := NewGSC(GSCCredentials{ClientID: client, ClientSecret: secret, RefreshToken: refresh}, HTTPOptions{
				Client: upstream.Client(), BaseURL: upstream.URL, TokenURL: upstream.URL + "/oauth",
			})
			if err != nil {
				t.Fatal(err)
			}
			err = c.VerifyProperty(t.Context(), origin+"/", origin)
			want := ProviderError{Code: tc.code, HTTPStatus: tc.status, Retryable: tc.retryable}
			var got *ProviderError
			if !errors.As(err, &got) || *got != want || err.Error() != tc.code {
				t.Fatal("refresh result did not match the expected safe classification")
			}
			metadata, err := json.Marshal(got)
			if err != nil || strings.Contains(string(metadata), secret) || strings.Contains(string(metadata), refresh) || strings.Contains(string(metadata), "error_description") {
				t.Fatal("provider data escaped into OAuth diagnostics")
			}
			if refreshCalls.Load() != 1 || resourceCalls.Load() != 0 {
				t.Fatal("failed authorization reached Search Console or repeated the refresh")
			}
		})
	}
}

func TestGSCPropertyPermissionFailureIsSeparateFromOAuth(t *testing.T) {
	const origin = "https://tenant.example.test"
	client := gscFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.EscapedPath() != "/webmasters/v3/sites/https:%2F%2Ftenant.example.test%2F" {
			t.Error("expected the exact property verification request")
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"invalid_client","error_description":"fixture-secret"}`)
	}, 0)
	err := client.VerifyProperty(t.Context(), origin+"/", origin)
	var got *ProviderError
	if !errors.As(err, &got) || *got != (ProviderError{Code: "gsc_property_denied", HTTPStatus: http.StatusForbidden}) {
		t.Fatal("Search Console property denial lost its separate classification")
	}
}

func readGSCFixtureQuery(t *testing.T, req *http.Request) gscQuery {
	t.Helper()
	var query gscQuery
	if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&query) != nil ||
		!strings.HasSuffix(req.URL.Path, "/searchAnalytics/query") || query.Type != "web" {
		t.Errorf("unexpected Search Analytics request: %s %s", req.Method, req.URL.Path)
	}
	return query
}

func TestGSCPagesAndReportedQueriesUseIndependentFinalPagination(t *testing.T) {
	const property, origin = "sc-domain:example.test", "https://tenant.example.test"
	var scopedRequests atomic.Int32
	client := gscFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			if req.URL.Path != "/webmasters/v3/sites/"+property {
				t.Errorf("unexpected property request: %s", req.URL.Path)
			}
			sendSearchFixture(t, w, map[string]any{"siteUrl": property, "permissionLevel": "siteFullUser"})
			return
		}
		query := readGSCFixtureQuery(t, req)
		if slices.Equal(query.Dimensions, []string{"date"}) {
			if query.DataState != "all" || query.Aggregation != "byProperty" ||
				query.StartDate != "2025-01-01" || query.EndDate != "2025-01-04" ||
				len(query.Filters) != 0 {
				t.Errorf("wrong coverage request: %+v", query)
			}
			fmt.Fprint(w, `{"responseAggregationType":"byProperty","metadata":{"first_incomplete_date":"2025-01-04"},"rows":[{"keys":["2025-01-01"]},{"keys":["2025-01-03"]},{"keys":["2025-01-04"]}]}`)
			return
		}
		scopedRequests.Add(1)
		if query.DataState != "final" || query.Aggregation != "auto" || query.StartDate != query.EndDate ||
			len(query.Filters) != 1 || len(query.Filters[0].Filters) != 1 || query.RowLimit != 1 {
			t.Errorf("wrong scoped request: %+v", query)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		filter := query.Filters[0].Filters[0]
		pattern, err := regexp.Compile(filter.Expression)
		if err != nil || filter.Dimension != "page" || filter.Operator != "includingRegex" ||
			!pattern.MatchString(origin+"/docs") || !pattern.MatchString(origin+"/products") ||
			pattern.MatchString("https://other.example.test/docs") || pattern.MatchString(origin+"/docs/extra") {
			t.Errorf("scope filter accepted an unauthorized page: %+v", filter)
		}
		if query.StartDate == "2025-01-03" {
			fmt.Fprint(w, `{"responseAggregationType":"byPage"}`)
			return
		}
		if query.StartDate != "2025-01-01" {
			t.Errorf("included absent or provisional date: %s", query.StartDate)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch {
		case slices.Equal(query.Dimensions, []string{"page"}) && query.StartRow == 0:
			fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[{"keys":["https://tenant.example.test/docs"],"clicks":6,"impressions":10,"position":2.5}]}`)
		case slices.Equal(query.Dimensions, []string{"page"}) && query.StartRow == 1:
			fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[{"keys":["https://tenant.example.test/products"],"clicks":0,"impressions":3,"position":6}]}`)
		case slices.Equal(query.Dimensions, []string{"page", "query"}) && query.StartRow == 0:
			fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[{"keys":["https://tenant.example.test/docs","what is indexing"],"clicks":1,"impressions":2,"position":3}]}`)
		default:
			fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[]}`)
		}
	}, 1)
	if err := client.VerifyProperty(t.Context(), property, origin); err != nil {
		t.Fatal(err)
	}
	result, err := client.Search(t.Context(), GSCRequest{Property: property, Origin: origin, Paths: []string{"/docs", "/products"},
		StartDate: "2025-01-01", EndDate: "2025-01-04"})
	wantDays := []GSCDay{{"2025-01-01", GSCFinal}, {"2025-01-02", GSCNoData}, {"2025-01-03", GSCEmpty}, {"2025-01-04", GSCIncomplete}}
	if err != nil || result.Complete || result.ObservedAt.IsZero() || !slices.Equal(result.Coverage, wantDays) ||
		len(result.URLRows) != 2 || result.URLRows[0].Impressions != 10 || result.URLRows[1].Clicks != 0 ||
		len(result.QueryRows) != 1 || result.QueryRows[0].Impressions != 2 || scopedRequests.Load() != 7 {
		t.Fatalf("unexpected synchronized Search Console data: %+v, calls=%d err=%v", result, scopedRequests.Load(), err)
	}
}

func TestGSCIncompletePaginationAndScopeCannotPublish(t *testing.T) {
	for _, tc := range []struct {
		name string
		code string
	}{
		{name: "interrupted page", code: "gsc_unavailable"},
		{name: "other authorized host", code: "gsc_invalid_row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := gscFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
				query := readGSCFixtureQuery(t, req)
				switch {
				case slices.Equal(query.Dimensions, []string{"date"}):
					fmt.Fprint(w, `{"responseAggregationType":"byProperty","rows":[{"keys":["2025-01-01"]}]}`)
				case len(query.Dimensions) == 1 && query.StartRow == 0:
					fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[{"keys":["https://tenant.example.test/docs"],"clicks":2,"impressions":8,"position":4}]}`)
				case len(query.Dimensions) == 1:
					fmt.Fprint(w, `{"responseAggregationType":"byPage"}`)
				case query.StartRow == 0:
					fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[{"keys":["https://tenant.example.test/docs","indexing"],"clicks":1,"impressions":3,"position":4}]}`)
				case tc.name == "interrupted page":
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[{"keys":["https://other.example.test/docs","unrelated"],"clicks":1,"impressions":3,"position":4}]}`)
				}
			}, 1)
			result, err := client.Search(t.Context(), GSCRequest{Property: "sc-domain:example.test", Origin: "https://tenant.example.test",
				Paths: []string{"/docs"}, StartDate: "2025-01-01", EndDate: "2025-01-01"})
			var failure *ProviderError
			if !errors.As(err, &failure) || failure.Code != tc.code || result.Complete || !result.ObservedAt.IsZero() ||
				len(result.URLRows) != 1 || len(result.QueryRows) != 0 || len(result.Coverage) != 0 {
				t.Fatalf("partial or out-of-scope response escaped validation: %+v %v", result, err)
			}
		})
	}
}

func TestGSCVerifiesPermissionAndURLPrefixScope(t *testing.T) {
	const origin = "https://tenant.example.test"
	var checks atomic.Int32
	client := gscFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		checks.Add(1)
		if req.Method != http.MethodGet || !strings.HasSuffix(req.URL.EscapedPath(), "https:%2F%2Ftenant.example.test%2Fdocs%2F") {
			t.Errorf("URL-prefix property did not occupy one path segment: %s", req.URL.EscapedPath())
		}
		fmt.Fprint(w, `{"siteUrl":"https://tenant.example.test/docs/","permissionLevel":"siteUnverifiedUser"}`)
	}, 1)
	err := client.VerifyProperty(t.Context(), origin+"/docs/", origin)
	var failure *ProviderError
	if !errors.As(err, &failure) || failure.Code != "gsc_property_denied" {
		t.Fatalf("accepted unauthorized property: %v", err)
	}
	for _, property := range []string{"sc-domain:notexample.test", "sc-domain:other.example.test", "http://tenant.example.test/", origin + "/../other"} {
		if err := client.VerifyProperty(t.Context(), property, origin); err == nil {
			t.Errorf("accepted unrelated property %q", property)
		}
	}
	if _, err := client.Search(t.Context(), GSCRequest{Property: origin + "/docs/", Origin: origin,
		Paths: []string{"/docs"}, StartDate: "2025-01-01", EndDate: "2025-01-01"}); err == nil {
		t.Fatal("a prefix with a trailing slash covered an unowned path")
	}
	if checks.Load() != 1 {
		t.Fatalf("out-of-scope requests reached the provider %d times", checks.Load())
	}
}

func TestGSCSiteResearchCoversVerifiedDirectoryAndRejectsSibling(t *testing.T) {
	const origin = "https://tenant.example.test"
	property := origin + "/docs/"
	var sibling atomic.Bool
	client := gscFixtureClient(t, func(w http.ResponseWriter, req *http.Request) {
		query := readGSCFixtureQuery(t, req)
		if slices.Equal(query.Dimensions, []string{"date"}) {
			fmt.Fprint(w, `{"responseAggregationType":"byProperty","rows":[{"keys":["2025-01-01"]}]}`)
			return
		}
		if query.Filters[0].Filters[0].Expression != "^https://tenant\\.example\\.test/docs/" {
			t.Errorf("unexpected GSC research scope: %+v", query.Filters)
		}
		if len(query.Dimensions) == 2 {
			fmt.Fprint(w, `{"responseAggregationType":"byPage","rows":[]}`)
			return
		}
		page := origin + "/docs/later-in-catalog/"
		if sibling.Load() {
			page = origin + "/docs-private/outside/"
		}
		sendSearchFixture(t, w, map[string]any{"responseAggregationType": "byPage", "rows": []any{
			map[string]any{"keys": []string{page}, "clicks": 2, "impressions": 14, "position": 5},
		}})
	}, 4)
	req := GSCRequest{Property: property, Origin: origin, SiteResearch: true, StartDate: "2025-01-01", EndDate: "2025-01-01"}
	got, err := client.Search(t.Context(), req)
	if err != nil || !got.Complete || len(got.URLRows) != 1 || !strings.HasSuffix(got.URLRows[0].Page, "/later-in-catalog/") {
		t.Fatalf("verified directory research failed: %+v %v", got, err)
	}
	sibling.Store(true)
	if got, err := client.Search(t.Context(), req); err == nil || got.Complete {
		t.Fatalf("provider returned data outside the verified subdirectory: %+v %v", got, err)
	}
}
