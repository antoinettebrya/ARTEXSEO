package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

const wpRoute = "/api/seo/v1/sites/{site}/wordpress"

var wpRequestKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

func (s *Server) registerSEOWordPress(mux *http.ServeMux) {
	mux.HandleFunc("GET "+wpRoute, s.wpConnection)
	mux.HandleFunc("PUT "+wpRoute, s.wpConnect)
	mux.HandleFunc("POST "+wpRoute+"/disable", s.wpDisable)
	mux.HandleFunc("POST "+wpRoute+"/health", s.wpHealth)
	mux.HandleFunc("POST "+wpRoute+"/discover", s.wpDiscover)
	mux.HandleFunc("GET "+wpRoute+"/objects/{kind}", s.wpList)
	mux.HandleFunc("GET "+wpRoute+"/objects/{kind}/{object}/revisions", s.wpRevisions)
	mux.HandleFunc("POST "+wpRoute+"/objects/bind", s.wpBind)
	mux.HandleFunc("GET "+wpRoute+"/approvals/{approval}", s.wpApproval)
	mux.HandleFunc("POST "+wpRoute+"/approvals/{approval}/decision", s.wpDecision)
	mux.HandleFunc("POST "+wpRoute+"/approvals/{approval}/preflight", s.wpPreflight)
	mux.HandleFunc("POST "+wpRoute+"/approvals/{approval}/execute", s.wpExecute)
	mux.HandleFunc("GET "+wpRoute+"/executions/{execution}", s.wpExecutionDetail)
	mux.HandleFunc("POST "+wpRoute+"/executions/{execution}/reconcile", s.wpReconcile)
	mux.HandleFunc("POST "+wpRoute+"/executions/{execution}/restore", s.wpRestore)
	mux.HandleFunc("POST "+wpRoute+"/executions/{execution}/cancel", s.wpCancel)
}

func wpMemberRoute(pattern string) bool {
	switch pattern {
	case "GET " + wpRoute, "POST " + wpRoute + "/health",
		"GET " + wpRoute + "/objects/{kind}", "GET " + wpRoute + "/objects/{kind}/{object}/revisions",
		"GET " + wpRoute + "/approvals/{approval}", "POST " + wpRoute + "/approvals/{approval}/decision",
		"POST " + wpRoute + "/approvals/{approval}/preflight", "POST " + wpRoute + "/approvals/{approval}/execute",
		"GET " + wpRoute + "/executions/{execution}", "POST " + wpRoute + "/executions/{execution}/reconcile",
		"POST " + wpRoute + "/executions/{execution}/restore", "POST " + wpRoute + "/executions/{execution}/cancel",
		"POST " + wpRoute + "/objects/bind":
		return true
	}
	return false
}

func wpError(w http.ResponseWriter, err error) {
	var status int
	switch {
	case errors.Is(err, wordpress.ErrInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, db.ErrSEOBridgeDenied), errors.Is(err, wordpress.ErrAuth):
		status = http.StatusForbidden
	case errors.Is(err, wordpress.ErrAbsent), errors.Is(err, db.ErrSEOTaskNotFound):
		status = http.StatusNotFound
	case errors.Is(err, db.ErrSEOBridgeState), errors.Is(err, wordpress.ErrIdentity),
		errors.Is(err, wordpress.ErrConflict), errors.Is(err, wordpress.ErrUnsupported):
		status = http.StatusConflict
	case errors.Is(err, wordpress.ErrRemote), errors.Is(err, wordpress.ErrRedirect):
		status = http.StatusBadGateway
	default:
		// Avoid upstream bodies, SQL values and provider credentials in errors.
		var code interface{ SQLState() string }
		if errors.As(err, &code) {
			slog.Warn("WordPress ledger request failed", "sqlstate", code.SQLState())
		}
		writeErr(w, http.StatusServiceUnavailable, "WordPress ledger is unavailable")
		return
	}
	writeErr(w, status, err.Error())
}

func (s *Server) wpTransaction(w http.ResponseWriter, r *http.Request) *db.SEOBridgeTx {
	w.Header().Set("Cache-Control", "no-store")
	registry := s.requireSEORegistry(w)
	if registry == nil {
		return nil
	}
	if seoMemberFrom(r).ID != "" && r.Method != http.MethodGet && !seoMemberSameOrigin(r) {
		wpError(w, db.ErrSEOBridgeDenied)
		return nil
	}
	tx, err := registry.pg.BeginSEOBridge(r.Context(), r.PathValue("site"), seoMemberFrom(r).ID)
	if err != nil {
		wpError(w, err)
		return nil
	}
	return tx
}

func wpPersonal(r *http.Request, tx *db.SEOBridgeTx) (db.SEOBridgeMember, error) {
	session, err := r.Cookie(seoMemberCookie)
	if err != nil {
		return db.SEOBridgeMember{}, db.ErrSEOBridgeDenied
	}
	return tx.Member(seoMemberFrom(r).ID, session.Value)
}

func wpOperator(r *http.Request, tx *db.SEOBridgeTx) (db.SEOBridgeMember, error) {
	m, err := wpPersonal(r, tx)
	if err == nil && !m.Operator() {
		err = db.ErrSEOBridgeDenied
	}
	return m, err
}

func wpRespond(w http.ResponseWriter, tx *db.SEOBridgeTx, status int, out any, err error) {
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		wpError(w, err)
		return
	}
	writeJSON(w, status, out)
}

func (s *Server) wpConnector(c db.SEOBridgeConnection) (wordpress.Connector, error) {
	credential, err := c.Credential()
	if err != nil {
		return wordpress.Connector{}, err
	}
	return wordpress.New(c.Origin, c.Site, credential, s.seoWordPressTransport)
}

func (s *Server) wpConnect(w http.ResponseWriter, r *http.Request) {
	var input struct {
		wordpress.Credential
		Remote   string  `json:"remote_site_identity"`
		Revision int     `json:"expected_revision"`
		Pairing  *string `json:"pairing_code"`
	}
	if !decodeSEORequest(w, r, &input) {
		return
	}
	var pairing wordpress.PairingCode
	if input.Pairing != nil {
		if input.Remote != "" || input.Credential != (wordpress.Credential{}) {
			wpError(w, wordpress.ErrInvalid)
			return
		}
		var err error
		pairing, err = wordpress.ParsePairingCode(*input.Pairing)
		if err != nil {
			wpError(w, err)
			return
		}
		input.Remote, input.Credential = pairing.Identity, pairing.Credential
	}
	if !wordpress.ValidID(input.Remote) || input.Revision < 0 {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	if input.Pairing != nil && pairing.Origin != tx.Site.Origin {
		wpError(w, wordpress.ErrIdentity)
		return
	}
	current, err := tx.Connection("")
	if err != nil && !errors.Is(err, db.ErrSEOTaskNotFound) {
		wpError(w, err)
		return
	}
	if input.Revision != current.Revision || tx.Site.Status != "active" ||
		(current.ID != "" && current.Remote != input.Remote && current.Status != "disabled") {
		wpError(w, db.ErrSEOBridgeState)
		return
	}
	// Verify the expected installation and signing key before persisting secrets.
	client, err := wordpress.New(tx.Site.Origin, tx.Site.ID, input.Credential, s.seoWordPressTransport)
	if err != nil {
		wpError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 16*time.Second)
	defer cancel()
	if input.Pairing != nil {
		if err := client.Pair(ctx, input.Remote); err != nil {
			wpError(w, err)
			return
		}
	}
	identity, err := client.GetSiteIdentity(ctx)
	if err == nil && identity.RemoteID != input.Remote {
		err = wordpress.ErrIdentity
	}
	if err != nil {
		wpError(w, err)
		return
	}
	profile, err := client.DiscoverCapabilities(ctx)
	if err == nil && profile.Identity != identity {
		err = wordpress.ErrIdentity
	}
	if err != nil {
		wpError(w, err)
		return
	}
	c, err := tx.SaveConnection(profile, input.Credential)
	wpRespond(w, tx, http.StatusOK, c, err)
}

func (s *Server) wpConnection(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	c, err := tx.Connection("")
	var connection *db.SEOBridgeConnection
	if err == nil {
		connection = &c
	} else if errors.Is(err, db.ErrSEOTaskNotFound) {
		err = nil
	}
	member, _ := wpPersonal(r, tx)
	writePilot := connection != nil && s.wpPilot().matches(c)
	wpRespond(w, tx, http.StatusOK, map[string]any{"connection": connection, "can_operate": member.Operator(),
		"can_review": member.Reviewer(), "write_pilot": writePilot}, err)
}

func (s *Server) wpDisable(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	wpRespond(w, tx, http.StatusOK, map[string]string{"status": "disabled"}, tx.DisableConnection())
}

func (s *Server) activeWPClient(ctx context.Context, tx *db.SEOBridgeTx) (db.SEOBridgeConnection, wordpress.Connector, error) {
	c, err := tx.Connection("")
	if err != nil {
		return c, wordpress.Connector{}, err
	}
	if c.Status != "verified" || tx.Site.Status != "active" {
		return c, wordpress.Connector{}, db.ErrSEOBridgeState
	}
	wc, err := s.wpConnector(c)
	if err == nil {
		err = wc.HealthCheck(ctx, c.Profile.Identity)
	}
	return c, wc, err
}

func (s *Server) wpHealth(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	c, _, err := s.activeWPClient(r.Context(), tx)
	wpRespond(w, tx, http.StatusOK, map[string]any{"healthy": true, "connection_revision": c.Revision}, err)
}

func (s *Server) wpDiscover(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision int `json:"expected_revision"`
	}
	if !decodeSEORequest(w, r, &in) {
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	c, err := tx.Connection("")
	if err != nil {
		wpError(w, err)
		return
	}
	if in.Revision != c.Revision || c.Status != "verified" || tx.Site.Status != "active" {
		wpError(w, db.ErrSEOBridgeState)
		return
	}
	credential, err := c.Credential()
	if err != nil {
		wpError(w, err)
		return
	}
	wc, err := s.wpConnector(c)
	if err != nil {
		wpError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 16*time.Second)
	defer cancel()
	p, err := wc.DiscoverCapabilities(ctx)
	if err == nil && (p.Identity.RemoteID != c.Remote || p.Identity.UserID != c.Profile.Identity.UserID) {
		err = wordpress.ErrIdentity
	}
	if err == nil {
		c, err = tx.SaveConnection(p, credential)
	}
	wpRespond(w, tx, http.StatusOK, c, err)
}

func (s *Server) wpList(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	_, wc, err := s.activeWPClient(r.Context(), tx)
	if err != nil {
		wpError(w, err)
		return
	}
	objects, err := wc.List(r.Context(), r.PathValue("kind"))
	if objects == nil {
		objects = []wordpress.Object{}
	}
	wpRespond(w, tx, http.StatusOK, map[string]any{"objects": objects}, err)
}

func (s *Server) wpRevisions(w http.ResponseWriter, r *http.Request) {
	object, err := strconv.ParseInt(r.PathValue("object"), 10, 64)
	if err != nil || object <= 0 {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	_, wc, err := s.activeWPClient(r.Context(), tx)
	if err != nil {
		wpError(w, err)
		return
	}
	items, err := wc.ReadRevisions(r.Context(), r.PathValue("kind"), object, 0)
	if items == nil {
		items = []wordpress.Object{}
	}
	wpRespond(w, tx, http.StatusOK, map[string]any{"revisions": items}, err)
}

func (s *Server) wpBind(w http.ResponseWriter, r *http.Request) {
	var in db.SEOBridgeObject
	if !decodeSEORequest(w, r, &in) {
		return
	}
	if in.ID <= 0 || (in.Kind != "post" && in.Kind != "page") || in.PageID != "" {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	if _, err := wpOperator(r, tx); err != nil {
		wpError(w, err)
		return
	}
	if !slices.Contains(tx.Site.Paths, in.Path) {
		wpError(w, wordpress.ErrConflict)
		return
	}
	c, wc, err := s.activeWPClient(r.Context(), tx)
	if err != nil {
		wpError(w, err)
		return
	}
	remote, err := wc.ReadBack(r.Context(), in.Kind, in.ID)
	if err != nil || remote.Status != "draft" || remote.Author != c.Profile.Identity.UserID || remote.Version() == "" {
		_, err = wc.PublishedTarget(r.Context(), in.Kind, in.ID, in.Path)
		remote = wordpress.Object{}
	}
	if err == nil {
		err = tx.RememberObject(c, in, remote, 0)
	}
	wpRespond(w, tx, http.StatusOK, in, err)
}

func (s *Server) wpApproval(w http.ResponseWriter, r *http.Request) {
	if !wordpress.ValidID(r.PathValue("approval")) {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	a, err := tx.Approval(r.PathValue("approval"))
	view := struct {
		db.SEOBridgeApproval
		Changes map[string]json.RawMessage `json:"proposed_changes,omitempty"`
	}{SEOBridgeApproval: a}
	if err == nil && (a.Status == "pending" || a.Status == "approved") &&
		tx.AuthorizeApproval(&a, a.Version, a.Status == "approved") == nil && len(a.ProposalData) <= 1<<20 {
		var draft map[string]json.RawMessage
		if json.Unmarshal(a.ProposalData, &draft) == nil {
			view.Changes = map[string]json.RawMessage{}
			for _, key := range []string{"before", "after", "diff", "operations"} {
				if value, ok := draft[key]; ok {
					view.Changes[key] = value
				}
			}
		}
	}
	wpRespond(w, tx, http.StatusOK, view, err)
}

func wpKey(r *http.Request) string {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) == 1 && wpRequestKey.MatchString(keys[0]) {
		return keys[0]
	}
	return ""
}

func (s *Server) wpDecision(w http.ResponseWriter, r *http.Request) {
	var d db.SEOBridgeDecision
	if !decodeSEORequest(w, r, &d) {
		return
	}
	approval, key := r.PathValue("approval"), wpKey(r)
	if !wordpress.ValidID(approval) || key == "" || d.Version < 1 || d.Version >= 2147483647 ||
		len([]rune(d.Note)) > 500 || !slices.Contains([]string{"approved", "rejected", "revoked"}, d.Status) {
		wpError(w, wordpress.ErrInvalid)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	member, err := wpPersonal(r, tx)
	if err != nil {
		wpError(w, err)
		return
	}
	a, err := tx.Approval(approval)
	if err == nil {
		err = tx.Decide(a, member, d, key)
	}
	if err == nil {
		a, err = tx.Approval(approval)
	}
	wpRespond(w, tx, http.StatusOK, a, err)
}
