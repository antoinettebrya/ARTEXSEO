package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
	"golang.org/x/crypto/argon2"
)

type seoMCPFixture struct {
	name            string
	site            string
	permissionWrong bool
}

func (c *seoMCPFixture) Tools(context.Context) ([]actool.CoreTool, error) {
	return []actool.CoreTool{
		actool.Build(actool.Spec{Name: "unrelated_tool"}),
		actool.Build(actool.Spec{Name: seoMCPToolName(c.name), Schema: map[string]any{
			"type": "object", "properties": map[string]any{
				"site_id": map[string]any{"type": "string"},
				"paths":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
		}}),
	}, nil
}

func (c *seoMCPFixture) Call(_ context.Context, key string, raw any) (string, error) {
	args, ok := raw.(map[string]any)
	paths, _ := args["paths"].([]string)
	if !ok || key != seoMCPSummaryTool || args["site_id"] != c.site || !slices.Equal(paths, []string{"/news"}) {
		return "", fmt.Errorf("MCP escaped the approved scope: %s %v", key, raw)
	}
	path := "/news"
	if c.permissionWrong {
		path = "/unapproved"
	}
	return fmt.Sprintf(`{"site_id":%q,"origin":%q,"pages":[{"path":%q,"status_code":200}]}`, c.site, "https://"+c.site+".example", path), nil
}

func (c *seoMCPFixture) Close() error { return nil }

func TestSEORegistryKeepsLegacyRowsOutsideScopeAndUsesApprovedMCP(t *testing.T) {
	pg := seoRuntimeTestDB(t)
	if _, err := pg.Exec(`INSERT INTO public.agents(key,name,role,enabled) VALUES ('seo_image','legacy collision','assistant',true)`); err != nil {
		t.Fatal(err)
	}
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	key := []byte("registry-fixture-signing-key")
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: key, skillDir: "../skills"}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	legacy, err := pg.GetAgentByKey("seo_image")
	if err != nil || legacy == nil || legacy.Name != "legacy collision" || !legacy.Enabled {
		t.Fatal("legacy role row was overwritten during migration")
	}
	if managed, err := pg.SEOAgent(t.Context(), "seo_image"); err != nil || managed != nil {
		t.Fatalf("legacy role was promoted: %+v (%v)", managed, err)
	}
	for _, site := range []db.SEOSite{
		{ID: "alpha", Name: "First site", Origin: "https://alpha.example", Pages: []string{"/", "/news"}},
		{ID: "beta", Name: "Second site", Origin: "https://beta.example"},
	} {
		if _, err := pg.RegisterSEOSite(t.Context(), site); err != nil {
			t.Fatal(err)
		}
	}
	registry := s.engine.seoRegistry
	var fixture *seoMCPFixture
	registry.connect = func(_ context.Context, row *db.MCPServer) (mcpClient, error) {
		if row.Transport != "http" || row.Insecure || row.URL != "https://alpha.example/mcp" ||
			!strings.Contains(string(row.Env), "fixture-bearer") {
			t.Fatalf("unexpected MCP configuration: transport=%s URL=%s", row.Transport, row.URL)
		}
		if fixture == nil {
			fixture = &seoMCPFixture{name: row.Name, site: "alpha"}
		}
		return fixture, nil
	}
	token, err := signJWT(key)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	request := func(method, path, body string, admin bool, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if admin {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), "fixture-bearer") {
			t.Fatalf("%s %s status=%d want=%d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	path := "/api/seo/v1/sites/alpha/mcp"
	request("GET", "/api/seo/v1/registry", "", false, 401)
	list := request("GET", "/api/seo/v1/registry", "", true, 200)
	if !strings.Contains(list, seoReadPages) || !strings.Contains(list, seoPlanningSkill) || strings.Contains(list, "legacy collision") {
		t.Fatal("unexpected shared registry inventory")
	}
	request("POST", "/api/mcp/1/refresh", "{}", true, 410)
	request("PUT", path, `{"endpoint":"https://beta.example/mcp","enabled":true}`, true, 400)
	request("PUT", path, `{"endpoint":"http://alpha.example/mcp","enabled":true}`, true, 400)
	request("PUT", path, `{"endpoint":"https://alpha.example/mcp","enabled":true,"token":"fixture-bearer"}`, true, 200)
	request("POST", path+"/discover", "{}", true, 200)
	connection, err := pg.SEOMCP(t.Context(), "alpha", seoMCPSummaryTool, true)
	if err != nil || connection == nil || !connection.Approved {
		t.Fatalf("connection discovery failed: %v", err)
	}
	names, err := pg.MCPToolNames(connection.ID)
	if err != nil || !slices.Equal(names, []string{seoMCPToolName(connection.Name)}) {
		t.Fatalf("unexpected discovered capabilities: %v (%v)", names, err)
	}
	var encrypted string
	if err := pg.QueryRow("SELECT env FROM public.mcp_servers WHERE id=$1", connection.ID).Scan(&encrypted); err != nil ||
		!strings.Contains(encrypted, "enc:v1:") || strings.Contains(encrypted, "fixture-bearer") {
		t.Fatal("MCP token was not sealed by the shared credential store")
	}
	stage := db.SEOTaskStage{SiteID: "alpha", SEOTaskDetails: db.SEOTaskDetails{
		Scope: db.SEOTaskScope{Origin: "https://alpha.example", Paths: []string{"/news"}},
	}}
	if summary, err := registry.readMCPSummary(t.Context(), connection, stage); err != nil || len(summary.Pages) != 1 {
		t.Fatalf("scoped shared MCP call failed: %v", err)
	}
	fixture.permissionWrong = true
	if _, err := registry.readMCPSummary(t.Context(), connection, stage); err == nil {
		t.Fatal("out-of-scope MCP result was accepted")
	}
	request("PUT", path, `{"endpoint":"https://alpha.example/new-mcp","enabled":true}`, true, 200)
	replaced, err := pg.SEOMCP(t.Context(), "alpha", seoMCPSummaryTool, true)
	if err != nil || replaced == nil || replaced.Approved || strings.Contains(string(replaced.Env), "fixture-bearer") {
		t.Fatal("changing the endpoint carried old credentials or discovery")
	}
	if err := pg.SaveSEOMCPDiscovery(t.Context(), connection, []db.MCPTool{{Name: seoMCPToolName(connection.Name)}}, ""); err != db.ErrSEOTaskInactive {
		t.Fatalf("stale discovery was not rejected: %v", err)
	}
}

func TestSEOConsoleMemberUsesExistingSessionAndSiteMembership(t *testing.T) {
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: []byte("console-fixture-key"), skillDir: "../skills"}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alpha", "beta"} {
		if _, err := pg.RegisterSEOSite(t.Context(), db.SEOSite{ID: id, Name: id, Origin: "https://" + id + ".example"}); err != nil {
			t.Fatal(err)
		}
	}
	const accountID = "26a9a26a-6785-4da6-bc77-442dfa7aedcc"
	const password = "fixture-long-password"
	salt := []byte("a16byte-test-sal")
	encode := base64.RawStdEncoding.EncodeToString
	hash := "$argon2id$v=19$m=19456,t=2,p=1$" + encode(salt) + "$" + encode(argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32))
	if _, err := pg.Exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at) VALUES ($1,'fixture-member',$2,now())`, accountID, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES ('alpha',$1,'site_owner',now(),now())`, accountID); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.pages(id,site_id,url_key,created_at,captured_at,record)
VALUES ('alpha-page','alpha','https://alpha.example/',now(),now(),'{}'), ('beta-page','beta','https://beta.example/',now(),now(),'{}')`); err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", "")
	var cookie *http.Cookie
	request := func(method, path, body, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "https://workspace.example"+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s status=%d want=%d: %s", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	const base = "/api/seo/v1/sites"
	login := fmt.Sprintf(`{"username":"fixture-member","password":%q}`, password)
	request("GET", base, "", "", 401)
	request("POST", "/api/auth/seo-login", login, "https://other.example", 403)
	reply := request("POST", "/api/auth/seo-login", login, "https://workspace.example", 200)
	for _, candidate := range reply.Result().Cookies() {
		if candidate.Name == seoMemberCookie {
			cookie = candidate
		}
	}
	if cookie == nil || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("missing secure member cookie attributes")
	}
	var sites struct {
		Member bool                `json:"member"`
		Sites  []db.SEOConsoleSite `json:"sites"`
	}
	if err := json.Unmarshal(request("GET", base, "", "", 200).Body.Bytes(), &sites); err != nil ||
		!sites.Member || len(sites.Sites) != 1 || sites.Sites[0].ID != "alpha" {
		t.Fatalf("unscoped site list: %+v (%v)", sites, err)
	}
	for _, name := range []string{"summary", "tasks", "findings", "traffic", "commands", "models", "assets", "sync", "workspace", "approvals", "cms"} {
		rr := request("GET", base+"/alpha/collections/"+name, "", "", 200)
		if strings.Contains(rr.Body.String(), "beta") || !json.Valid(rr.Body.Bytes()) {
			t.Fatalf("cross-site or invalid rows in %s", name)
		}
	}
	request("GET", base+"/beta/collections/assets", "", "", 404)
	request("POST", base, "{}", "", 403)
	request("GET", "/api/llm/profiles", "", "", 403)
	request("GET", "/api/seo/v1/registry", "", "", 403)
	request("GET", base+"/alpha/mcp", "", "", 403)
	if _, err := pg.Exec(`UPDATE seo.site_memberships SET revoked_at=now() WHERE account_id=$1`, accountID); err != nil {
		t.Fatal(err)
	}
	request("GET", base+"/alpha/collections/assets", "", "", 404)
	request("POST", "/api/auth/seo-logout", "{}", "https://workspace.example", 204)
	request("GET", base, "", "", 401)
}
