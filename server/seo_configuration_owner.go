package server

import (
	"net/http"

	"github.com/Autumn-27/artex/db"
)

// Workspace settings use the existing administrator session. Do not use this
// authority for personal approvals, execution, restoration or reconciliation.
func (s *Server) seoWorkspaceAdministrator(r *http.Request) bool {
	if seoMemberFrom(r).ID != "" || s.approver(r) != "ARTEX" {
		return false
	}
	return r.Method == http.MethodGet || r.Method == http.MethodHead || seoMemberSameOrigin(r)
}

func (s *Server) wpConfigurationOperator(r *http.Request, tx *db.SEOBridgeTx) (db.SEOBridgeMember, error) {
	if seoMemberFrom(r).ID != "" {
		return wpOperator(r, tx)
	}
	if !s.seoWorkspaceAdministrator(r) {
		return db.SEOBridgeMember{}, db.ErrSEOBridgeDenied
	}
	return tx.WorkspaceConfigurationOwner(r.Method != http.MethodGet && r.Method != http.MethodHead)
}
