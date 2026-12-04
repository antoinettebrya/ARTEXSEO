package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestSEOWorkspaceAdministratorCanConfigurePageCollection(t *testing.T) {
	const origin = "https://workspace.example"
	const site = "/api/seo/v1/sites/first-site"
	const other = "/api/seo/v1/sites/other-site"
	const pageSource = `{"enabled":true,"interval_hours":24,"settings":{"automatic":true}}`
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", origin)
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: []byte("owner-setup-fixture-key"), skillDir: "../skills"}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first-site", "other-site"} {
		if _, err := pg.RegisterSEOSite(t.Context(), db.SEOSite{ID: id, Name: id, Origin: "https://" + id + ".example"}); err != nil {
			t.Fatal(err)
		}
	}
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	request := func(method, route, body string, authorized bool, from string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", from)
		if authorized {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || len(w.Result().Cookies()) != 0 {
			t.Fatalf("%s %s returned %d, want %d", method, route, w.Code, want)
		}
		return w
	}
	prefs := site + "/autonomous/search-sources"
	request("PUT", prefs+"/pages", pageSource, false, origin, 401)
	request("PUT", prefs+"/pages", pageSource, true, "https://elsewhere.example", 403)
	var workspace db.SEOAutonomousWorkspace
	if err := json.Unmarshal(request("GET", site+"/autonomous", "", true, origin, 200).Body.Bytes(), &workspace); err != nil || !workspace.CanManage {
		t.Fatal("administrator could not open configuration for a fresh site")
	}
	var release struct {
		CanConfigure bool `json:"can_configure"`
		CanManage    bool `json:"can_manage"`
	}
	if err := json.Unmarshal(request("GET", site+"/autonomous/releases", "", true, origin, 200).Body.Bytes(), &release); err != nil ||
		!release.CanConfigure || release.CanManage {
		t.Fatal("administrator configuration and personal release execution privileges were not isolated")
	}
	var accounts int
	if err := pg.QueryRow(`SELECT count(*) FROM seo.accounts`).Scan(&accounts); err != nil || accounts != 0 {
		t.Fatal("unapproved requests or read-only configuration created an account")
	}
	request("PUT", prefs+"/pages", pageSource, true, origin, 200)
	var sources []db.SEOSearchSource
	if err := json.Unmarshal(request("GET", prefs, "", true, origin, 200).Body.Bytes(), &sources); err != nil {
		t.Fatal(err)
	}
	var otherSources []db.SEOSearchSource
	if err := json.Unmarshal(request("GET", other+"/autonomous/search-sources", "", true, origin, 200).Body.Bytes(), &otherSources); err != nil {
		t.Fatal(err)
	}
	for _, source := range otherSources {
		if source.Enabled {
			t.Fatal("source configuration changed another site")
		}
	}
	for _, source := range sources {
		if source.Source == "pages" && source.Enabled {
			return
		}
	}
	t.Fatal("page collection configuration was not persisted for the new owner")
}
