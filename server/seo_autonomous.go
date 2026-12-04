package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/db"
)

const autonomousRoute = "/api/seo/v1/sites/{site}/autonomous"
const seoTopicsRoute = "/api/seo/v1/sites/{site}/topics"

func (s *Server) registerSEOAutonomous(mux *http.ServeMux) {
	s.registerSEOPageCatalog(mux)
	mux.HandleFunc("GET "+autonomousRoute, s.getAutonomousWorkspace)
	mux.HandleFunc("PUT "+autonomousRoute+"/policy", s.saveAutonomousPolicy)
	mux.HandleFunc("POST "+autonomousRoute+"/tasks", s.createAutonomousTask)
	mux.HandleFunc("GET "+autonomousRoute+"/proposals/{proposal}", s.getAutonomousProposal)
	mux.HandleFunc("GET "+autonomousRoute+"/proposals/{proposal}/images/{asset}", s.getAutonomousImage)
	mux.HandleFunc("POST "+autonomousRoute+"/approvals/{approval}/revoke", s.revokeAutonomousApproval)
	mux.HandleFunc("GET "+autonomousRoute+"/releases", s.getReleaseWorkspace)
	mux.HandleFunc("PUT "+autonomousRoute+"/release-policy", s.saveReleasePolicy)
	mux.HandleFunc("POST "+autonomousRoute+"/releases/{release}/revoke", s.revokeRelease)
	mux.HandleFunc("POST "+autonomousRoute+"/releases/{release}/reconcile", s.reconcileRelease)
	mux.HandleFunc("GET "+autonomousRoute+"/search-sources", s.getSEOSearchSources)
	mux.HandleFunc("PUT "+autonomousRoute+"/search-sources/{source}", s.saveSEOSearchSource)
	mux.HandleFunc("POST "+autonomousRoute+"/search-sources/sync", s.createSEOSearchTask)
	mux.HandleFunc("GET "+seoTopicsRoute, s.listSEOTopics)
	mux.HandleFunc("GET "+seoTopicsRoute+"/policy", s.getSEOTopicGrowth)
	mux.HandleFunc("PUT "+seoTopicsRoute+"/policy", s.saveSEOTopicGrowth)
}

func seoAutonomousRoute(pattern string) bool {
	switch pattern {
	case "GET " + seoPageCatalogRoute, "PUT " + seoPageCatalogRoute + "/policy",
		"GET " + seoTemplateCatalogRoute, "GET " + seoTemplatePreviewRoute, "PUT " + seoTemplateCatalogRoute + "/policy",
		"GET " + autonomousRoute, "PUT " + autonomousRoute + "/policy", "POST " + autonomousRoute + "/tasks",
		"GET " + autonomousRoute + "/releases", "PUT " + autonomousRoute + "/release-policy",
		"POST " + autonomousRoute + "/releases/{release}/revoke", "POST " + autonomousRoute + "/releases/{release}/reconcile",
		"GET " + autonomousRoute + "/proposals/{proposal}/images/{asset}",
		"GET " + autonomousRoute + "/search-sources", "PUT " + autonomousRoute + "/search-sources/{source}",
		"POST " + autonomousRoute + "/search-sources/sync",
		"GET " + seoTopicsRoute, "GET " + seoTopicsRoute + "/policy", "PUT " + seoTopicsRoute + "/policy",
		"GET " + autonomousRoute + "/proposals/{proposal}", "POST " + autonomousRoute + "/approvals/{approval}/revoke":
		return true
	}
	return false
}

func (s *Server) getAutonomousImage(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	asset, err := tx.ProposalImagePreview(r.PathValue("proposal"), r.PathValue("asset"))
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(asset.Data)
}

func respondAutonomous(w http.ResponseWriter, tx *db.SEOBridgeTx, status int, body any, err error) {
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	writeJSON(w, status, body)
}

func (s *Server) getAutonomousWorkspace(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := s.wpConfigurationOperator(r, tx)
	if err != nil && !errors.Is(err, db.ErrSEOBridgeDenied) {
		writeSEOTaskError(w, err)
		return
	}
	canManage := err == nil && owner.Operator()
	view, err := tx.AutonomousWorkspace(canManage, canManage || seoMemberFrom(r).ID == "")
	respondAutonomous(w, tx, http.StatusOK, view, err)
}

func (s *Server) saveAutonomousPolicy(w http.ResponseWriter, r *http.Request) {
	var request db.SEOAutonomousPolicyChange
	if !decodeSEOJSON(w, r, &request, seoSiteRequestLimit) {
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := s.wpConfigurationOperator(r, tx)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	policy, err := tx.SaveAutonomousPolicy(owner, request)
	respondAutonomous(w, tx, http.StatusOK, policy, err)
}

func (s *Server) createAutonomousTask(w http.ResponseWriter, r *http.Request) {
	if s.requireSEORegistry(w) == nil {
		return
	}
	if s.engine.seoPlanProvider == nil {
		writeErr(w, http.StatusServiceUnavailable, "Shared SEO task submission is disabled.")
		return
	}
	member := seoMemberFrom(r)
	workspace := s.seoWorkspaceAdministrator(r)
	var session string
	if cookie, err := r.Cookie(seoMemberCookie); err == nil {
		session = cookie.Value
	}
	if !seoMemberSameOrigin(r) || !workspace && (member.ID == "" || session == "") {
		writeSEOTaskError(w, db.ErrSEOBridgeDenied)
		return
	}
	var request db.SEOTaskRequest
	if !decodeSEORequest(w, r, &request) {
		return
	}
	if (request.SiteID != "" && request.SiteID != r.PathValue("site")) || request.Content == nil ||
		(request.Kind != "" && request.Kind != db.SEOWorkflowKind) {
		writeSEOTaskError(w, db.ErrSEOTaskInput)
		return
	}
	request.SiteID, request.Kind = r.PathValue("site"), db.SEOWorkflowKind
	s.admitSEOSharedTask(w, r, request, member.ID, session, workspace)
}

func (s *Server) getAutonomousProposal(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := wpOperator(r, tx)
	if err != nil && !errors.Is(err, db.ErrSEOBridgeDenied) {
		writeSEOTaskError(w, err)
		return
	}
	proposal, err := tx.AutonomousProposal(r.PathValue("proposal"), err == nil && owner.Operator() || seoMemberFrom(r).ID == "")
	respondAutonomous(w, tx, http.StatusOK, proposal, err)
}

func (s *Server) revokeAutonomousApproval(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Reason string `json:"reason"`
	}
	if !decodeSEORequest(w, r, &request) {
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := wpOperator(r, tx)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	err = tx.RevokeAutonomousApproval(owner, r.PathValue("approval"), strings.TrimSpace(request.Reason))
	respondAutonomous(w, tx, http.StatusOK, map[string]bool{"revoked": true}, err)
}
