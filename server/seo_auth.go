package server

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

const seoMemberCookie = "__Host-artex_seo_account"

type seoMemberKey struct{}

func (s *Server) seoMemberLoginEnabled() bool {
	return s.m != nil && s.m.legacyHistoryOnly && os.Getenv("ARTEX_SEO_SINGLE_OPERATOR") != "1"
}

func seoMemberFrom(r *http.Request) db.SEOMember {
	member, _ := r.Context().Value(seoMemberKey{}).(db.SEOMember)
	return member
}

// The historical personal session is accepted only on the HTTPS origin of
// this deployment. An explicit origin is used behind an HTTPS reverse proxy.
func seoMemberOrigin(r *http.Request) string {
	origin := os.Getenv("ARTEX_SEO_PUBLIC_ORIGIN")
	if origin == "" && r.TLS != nil {
		origin = "https://" + strings.ToLower(r.Host)
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" ||
		origin != "https://"+u.Host || !strings.EqualFold(u.Host, r.Host) {
		return ""
	}
	return origin
}

func seoMemberSameOrigin(r *http.Request) bool {
	origin := seoMemberOrigin(r)
	content, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return origin != "" && r.Header.Get("Origin") == origin && content == "application/json" &&
		r.Header.Get("Sec-Fetch-Site") != "cross-site"
}

func setSEOMemberCookie(w http.ResponseWriter, token string) {
	cookie := &http.Cookie{Name: seoMemberCookie, Value: token, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(db.SEOMemberSessionTTL.Seconds())}
	if token == "" {
		cookie.MaxAge = -1
		cookie.Expires = time.Unix(1, 0)
	}
	http.SetCookie(w, cookie)
	w.Header().Set("Cache-Control", "no-store")
}

func (s *Server) resolveSEOMember(r *http.Request) (db.SEOMember, error) {
	if !s.seoMemberLoginEnabled() || s.engine == nil || s.engine.seoRegistry == nil || seoMemberOrigin(r) == "" {
		return db.SEOMember{}, db.ErrSEOMemberLogin
	}
	cookie, err := r.Cookie(seoMemberCookie)
	if err != nil {
		return db.SEOMember{}, db.ErrSEOMemberLogin
	}
	return s.m.pg.ResolveSEOMember(r.Context(), cookie.Value)
}

func (s *Server) seoMemberLogin(w http.ResponseWriter, r *http.Request) {
	if !s.seoMemberLoginEnabled() {
		writeErr(w, http.StatusForbidden, "此部署仅允许使用 ARTEX 管理员账号登录。")
		return
	}
	if !seoMemberSameOrigin(r) {
		writeErr(w, http.StatusForbidden, "site member sessions require the configured HTTPS origin")
		return
	}
	registry := s.requireSEORegistry(w)
	if registry == nil {
		return
	}
	var request struct{ Username, Password string }
	if !decodeSEORequest(w, r, &request) {
		return
	}
	login, valid := db.NormalizeSEOMemberLogin(request.Username)
	if !valid {
		writeErr(w, http.StatusUnauthorized, "incorrect username or password")
		return
	}
	ok, err := registry.pg.AllowSEOMemberLogin(r.Context(), clientIP(r, s.trustedProxies), login)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, errDataSourceUnavailable)
		return
	}
	if !ok {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusTooManyRequests, "too many login attempts")
		return
	}
	token, err := registry.pg.LoginSEOMember(r.Context(), login, request.Password)
	switch {
	case errors.Is(err, db.ErrSEOMemberLogin):
		writeErr(w, http.StatusUnauthorized, "incorrect username or password")
	case err != nil:
		writeErr(w, http.StatusServiceUnavailable, errDataSourceUnavailable)
	default:
		setSEOMemberCookie(w, token)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func (s *Server) seoMemberLogout(w http.ResponseWriter, r *http.Request) {
	if !seoMemberSameOrigin(r) {
		writeErr(w, http.StatusForbidden, "site member sessions require the configured HTTPS origin")
		return
	}
	registry := s.requireSEORegistry(w)
	if registry == nil {
		return
	}
	if cookie, err := r.Cookie(seoMemberCookie); err == nil {
		if err := registry.pg.LogoutSEOMember(r.Context(), cookie.Value); err != nil {
			writeErr(w, http.StatusServiceUnavailable, errDataSourceUnavailable)
			return
		}
	}
	setSEOMemberCookie(w, "")
	w.WriteHeader(http.StatusNoContent)
}
