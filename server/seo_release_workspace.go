package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func (s *Server) getReleaseWorkspace(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("launch_readiness") == "1" {
		s.getSEOLaunchReadiness(w, r)
		return
	}
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	_, err := wpOperator(r, tx)
	if err != nil && !errors.Is(err, db.ErrSEOBridgeDenied) {
		respondAutonomous(w, tx, http.StatusOK, nil, err)
		return
	}
	canManage := err == nil
	canConfigure := canManage
	if !canManage && s.seoWorkspaceAdministrator(r) {
		_, err = s.wpConfigurationOperator(r, tx)
		if err != nil && !errors.Is(err, db.ErrSEOBridgeDenied) {
			respondAutonomous(w, tx, http.StatusOK, nil, err)
			return
		}
		canConfigure = err == nil
	}
	out, err := tx.ReleaseWorkspace(canConfigure)
	out.CanManage = canManage
	if err == nil && canConfigure {
		if connection, lookupErr := tx.Connection(""); lookupErr == nil {
			out.PilotReady = currentWPReleasePilot().matches(connection)
		}
	}
	respondAutonomous(w, tx, http.StatusOK, struct {
		db.SEOReleaseWorkspace
		CanConfigure bool `json:"can_configure"`
	}{SEOReleaseWorkspace: out, CanConfigure: canConfigure}, err)
}

func (s *Server) saveReleasePolicy(w http.ResponseWriter, r *http.Request) {
	var request db.SEOReleasePolicyChange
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
		respondAutonomous(w, tx, http.StatusOK, nil, err)
		return
	}
	request.Settings.SEOAdapterVersion = ""
	if request.Settings.Enabled && request.Settings.SEOAdapter != "" {
		if request.Settings.SEOAdapter != wordpress.BridgeNativeSEO {
			respondAutonomous(w, tx, http.StatusOK, nil, db.ErrSEOTaskInput)
			return
		}
		c, err := tx.Connection("")
		if err != nil || c.Status != "verified" || c.Origin != tx.Site.Origin {
			respondAutonomous(w, tx, http.StatusOK, nil, db.ErrSEOReleaseAuthority)
			return
		}
		_, id, err := s.releaseClient(r.Context(), c)
		if err != nil || !id.SupportsSEO(request.Settings.SEOAdapter, id.SEOVersion) {
			respondAutonomous(w, tx, http.StatusOK, nil, db.ErrSEOReleaseAuthority)
			return
		}
		request.Settings.SEOAdapterVersion = id.SEOVersion
	}
	policy, err := tx.SaveReleasePolicy(owner, request)
	respondAutonomous(w, tx, http.StatusOK, policy, err)
}

func (s *Server) revokeRelease(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	owner, err := wpOperator(r, tx)
	if err == nil {
		err = tx.RevokeRelease(owner, r.PathValue("release"))
	}
	respondAutonomous(w, tx, http.StatusOK, map[string]bool{"revoked": true}, err)
}

func (s *Server) reconcileRelease(w http.ResponseWriter, r *http.Request) {
	tx := s.wpTransaction(w, r)
	if tx == nil {
		return
	}
	defer tx.Close()
	if _, err := wpOperator(r, tx); err != nil {
		respondAutonomous(w, tx, http.StatusOK, nil, err)
		return
	}
	op, err := tx.ReleaseOperation(r.PathValue("release"))
	if err == nil && op == nil {
		err = db.ErrSEOTaskNotFound
	}
	if err == nil && (op.Summary.Status != "dispatch" || time.Since(op.Command.Grant.Issued) >= 20*time.Second) {
		op, err = s.observeSEORelease(r.Context(), tx, op)
	}
	if err != nil {
		respondAutonomous(w, tx, http.StatusOK, nil, err)
		return
	}
	respondAutonomous(w, tx, http.StatusOK, op.Summary, nil)
}
