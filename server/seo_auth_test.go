package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

func TestSEOSingleOperatorRejectsMemberLoginAndKeepsAdmin(t *testing.T) {
	const origin = "https://workspace.example"
	const memberLogin = `{"username":"fixture-member","password":"fixture-member-password"}`
	const adminLogin = `{"username":"ARTEX","password":"fixture-admin-password"}`
	const sitesRoute = "/api/seo/v1/sites"
	t.Setenv("ARTEX_SEO_PUBLIC_ORIGIN", origin)
	t.Setenv("ARTEX_SEO_SINGLE_OPERATOR", "")
	pg := seoRuntimeTestDB(t)
	m := &Manager{pg: pg, legacyHistoryOnly: true, tasks: map[string]*Task{}}
	s := &Server{m: m, engine: NewEngine(m), ctx: t.Context(), jwtKey: []byte("single-operator-fixture-key"),
		skillDir: "../skills", loginLimit: newLoginLimiter(time.Now)}
	if err := s.prepareSEORegistry(); err != nil {
		t.Fatal(err)
	}
	adminHash, err := bcrypt.GenerateFromPassword([]byte("fixture-admin-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.SetSetting(s.passwordHashKey(), string(adminHash)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"member-site", "admin-site"} {
		if _, err := pg.RegisterSEOSite(t.Context(), db.SEOSite{ID: id, Name: id, Origin: "https://" + id + ".example"}); err != nil {
			t.Fatal(err)
		}
	}
	const account = "26a9a26a-6785-4da6-bc77-442dfa7aedcc"
	salt := []byte("a16byte-test-sal")
	encode := base64.RawStdEncoding.EncodeToString
	hash := "$argon2id$v=19$m=19456,t=2,p=1$" + encode(salt) + "$" +
		encode(argon2.IDKey([]byte("fixture-member-password"), salt, 2, 19*1024, 1, 32))
	if _, err := pg.Exec(`INSERT INTO seo.accounts(id,login,password_hash,created_at)
VALUES($1,'fixture-member',$2,now())`, account, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Exec(`INSERT INTO seo.site_memberships(site_id,account_id,role,created_at,updated_at)
VALUES('member-site',$1,'read_only',now(),now())`, account); err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	var cookie *http.Cookie
	var adminToken string
	request := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if adminToken != "" {
			r.Header.Set("Authorization", "Bearer "+adminToken)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, status)
		}
		return w
	}
	checkStatus := func(want bool) {
		t.Helper()
		var result struct {
			Initialized bool  `json:"initialized"`
			Enabled     *bool `json:"site_member_login_enabled"`
		}
		reply := request(http.MethodGet, "/api/auth/status", "", http.StatusOK)
		if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil || !result.Initialized ||
			result.Enabled == nil || *result.Enabled != want {
			t.Fatalf("unexpected auth status for member login availability %t", want)
		}
	}

	checkStatus(true)
	login := request(http.MethodPost, "/api/auth/seo-login", memberLogin, http.StatusOK)
	for _, candidate := range login.Result().Cookies() {
		if candidate.Name == seoMemberCookie {
			cookie = candidate
		}
	}
	if cookie == nil {
		t.Fatal("legacy login did not issue a member session")
	}
	request(http.MethodGet, sitesRoute, "", http.StatusOK)

	t.Setenv("ARTEX_SEO_SINGLE_OPERATOR", "1")
	checkStatus(false)
	blocked := request(http.MethodPost, "/api/auth/seo-login", memberLogin, http.StatusForbidden)
	if len(blocked.Result().Cookies()) != 0 {
		t.Fatal("disabled login issued a cookie")
	}
	request(http.MethodGet, sitesRoute, "", http.StatusUnauthorized)
	if member, err := pg.ResolveSEOMember(t.Context(), cookie.Value); err != nil || member.ID != account {
		t.Fatal("single operator mode changed the stored member session or account")
	}
	var count int
	if err := pg.QueryRow(`SELECT count(*) FROM seo.account_sessions WHERE account_id=$1`, account).Scan(&count); err != nil || count != 1 {
		t.Fatal("disabled login created or removed stored member sessions")
	}
	var admin struct{ Token string }
	login = request(http.MethodPost, "/api/auth/login", adminLogin, http.StatusOK)
	if err := json.Unmarshal(login.Body.Bytes(), &admin); err != nil || admin.Token == "" {
		t.Fatal("ARTEX login did not issue an admin token")
	}
	adminToken = admin.Token
	var workspace struct {
		Member bool                `json:"member"`
		Sites  []db.SEOConsoleSite `json:"sites"`
	}
	sites := request(http.MethodGet, sitesRoute, "", http.StatusOK)
	if err := json.Unmarshal(sites.Body.Bytes(), &workspace); err != nil || workspace.Member || len(workspace.Sites) != 2 {
		t.Fatal("admin token could not access the workspace using the existing login")
	}

	t.Setenv("ARTEX_SEO_SINGLE_OPERATOR", "0")
	legacy := &Server{m: &Manager{pg: pg}}
	handler = legacy.Handler()
	checkStatus(false)
}
