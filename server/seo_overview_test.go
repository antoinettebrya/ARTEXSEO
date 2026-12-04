package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestSEOOverviewIncludesAllVisibleSites(t *testing.T) {
	const route = "/api/seo/v1/overview"
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", "https://workspace.r4.test")
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: []byte("overview-fixture-key"), skillDir: "../skills"}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	admin, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	f := &wpFixture{t: t, pg: pg, router: s.Handler(), admin: admin, session: map[string]string{}}
	type overview struct {
		Sites []struct {
			ID    string           `json:"id"`
			Stats map[string]int64 `json:"stats"`
		} `json:"sites"`
		Totals map[string]int64 `json:"totals"`
		Recent []struct {
			SiteID string `json:"site_id"`
		} `json:"recent"`
	}
	request := func(query, member string, want int) (overview, string) {
		t.Helper()
		r := f.requestFor(http.MethodGet, route+query, member, nil, "")
		response := httptest.NewRecorder()
		f.router.ServeHTTP(response, r)
		if response.Code != want {
			t.Fatalf("overview %q returned %d, want %d: %s", query, response.Code, want, response.Body.String())
		}
		var result overview
		if want == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result, response.Body.String()
	}
	request("", "", http.StatusUnauthorized)
	if empty, _ := request("", "admin", http.StatusOK); len(empty.Sites) != 0 {
		t.Fatal("fresh workspace returned unexpected sites")
	}
	for _, site := range []string{"overview-a", "overview-hidden", "overview-zero"} {
		if _, err := pg.RegisterSEOSite(t.Context(), db.SEOSite{ID: site, Name: site, Origin: "https://" + site + ".example"}); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(`INSERT INTO seo.tasks(id,site_id,state,revision,created_at,updated_at,record)
SELECT 'overview-a-task-'||n,'overview-a','completed',1,now()-interval '40 days',now()-interval '40 days','{"goal":"visible activity"}'::jsonb
FROM generate_series(1,55) AS n`)
	f.exec(`INSERT INTO seo.tasks(id,site_id,state,revision,created_at,updated_at,record)
VALUES('overview-hidden-task','overview-hidden','failed',1,now(),now(),'{"goal":"private activity"}')`)
	viewer := f.member("overview-viewer", "read_only", "overview-a")
	f.exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES('overview-zero',$1,'read_only',now(),now())`, viewer)
	all, _ := request("?days=7", "admin", http.StatusOK)
	if len(all.Sites) != 3 || all.Totals["tasks"] != 56 {
		t.Fatalf("all-site lifetime tasks are incomplete: %d sites, totals %v", len(all.Sites), all.Totals)
	}
	filtered, _ := request("?days=90&site=overview-hidden", "admin", http.StatusOK)
	if len(filtered.Sites) != 3 || filtered.Totals["tasks"] != 1 || len(filtered.Recent) == 0 {
		t.Fatal("single-site selection should filter the statistics while retaining the permitted site list")
	}
	memberView, body := request("", viewer, http.StatusOK)
	if len(memberView.Sites) != 2 || memberView.Totals["tasks"] != 55 || strings.Contains(body, "overview-hidden") ||
		strings.Contains(body, "private activity") {
		t.Fatal("member overview omitted visible records or disclosed an unauthorized site")
	}
	request("?site=overview-hidden", viewer, http.StatusNotFound)
	request("?days=9", "admin", http.StatusBadRequest)
	f.exec(`UPDATE seo.site_memberships SET revoked_at=now() WHERE site_id='overview-a' AND account_id=$1`, viewer)
	if view, _ := request("", viewer, http.StatusOK); len(view.Sites) != 1 || view.Totals["tasks"] != 0 {
		t.Fatal("revoked membership still affected overview totals")
	}
}
