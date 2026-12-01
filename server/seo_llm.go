package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Autumn-27/artex/db"
)

// Core profiles already expose identifiers as strings. Keep them lossless in
// the SEO settings UI as well.
type seoModelBindingView struct {
	Role               string   `json:"role,omitempty"`
	Revision           int64    `json:"revision"`
	PrimaryProfileID   string   `json:"primary_profile_id"`
	BackupProfileIDs   []string `json:"backup_profile_ids"`
	LegacyRoleRevision int64    `json:"legacy_role_revision,omitempty"`
}

func seoBindingView(binding db.SEOModelBinding) seoModelBindingView {
	out := seoModelBindingView{
		Role: binding.Role, Revision: binding.Revision, PrimaryProfileID: i64s(binding.PrimaryProfileID),
		BackupProfileIDs: make([]string, 0, len(binding.BackupProfileIDs)), LegacyRoleRevision: binding.LegacyRoleRevision,
	}
	for _, id := range binding.BackupProfileIDs {
		out.BackupProfileIDs = append(out.BackupProfileIDs, i64s(id))
	}
	return out
}

func (s *Server) listSEOModelBindings(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	bindings, err := pg.SEOModelBindings(r.Context())
	if err != nil {
		writeSEOModelError(w, err)
		return
	}
	legacy, err := pg.SEOLegacyModelRoles(r.Context())
	if err != nil {
		writeSEOModelError(w, err)
		return
	}
	profiles, err := pg.SEOProfileStatuses(r.Context())
	if err != nil {
		writeSEOModelError(w, err)
		return
	}
	current := make([]seoModelBindingView, 0, len(bindings))
	for _, binding := range bindings {
		current = append(current, seoBindingView(binding))
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": current, "legacy_roles": legacy, "profiles": profiles})
}

func (s *Server) saveSEOModelBinding(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var request seoModelBindingView
	if err := decode(w, r, &request); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid SEO model binding")
		return
	}
	role := r.PathValue("role")
	primary, err := strconv.ParseInt(request.PrimaryProfileID, 10, 64)
	if err != nil || (request.Role != "" && role != request.Role) {
		writeSEOModelError(w, db.ErrSEOModelBindingInvalid)
		return
	}
	binding := db.SEOModelBinding{
		Role: role, Revision: request.Revision, PrimaryProfileID: primary, LegacyRoleRevision: request.LegacyRoleRevision,
	}
	for _, value := range request.BackupProfileIDs {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			writeSEOModelError(w, db.ErrSEOModelBindingInvalid)
			return
		}
		binding.BackupProfileIDs = append(binding.BackupProfileIDs, id)
	}
	saved, err := pg.SaveSEOModelBinding(r.Context(), binding)
	if err != nil {
		writeSEOModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, seoBindingView(saved))
}

func (s *Server) freezeSEOModelBinding(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var budget db.SEOModelBudget
	if err := decode(w, r, &budget); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid SEO model budget")
		return
	}
	snapshot, err := pg.FreezeSEOModelBinding(r.Context(), r.PathValue("role"), budget)
	if err != nil {
		writeSEOModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *Server) revokeSEOModelProfile(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeSEOModelError(w, db.ErrSEOModelBindingInvalid)
		return
	}
	if err := pg.RevokeSEOProfile(r.Context(), id); err != nil {
		writeSEOModelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func writeSEOModelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSEOModelBindingInvalid), errors.Is(err, db.ErrSEOModelBudget):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, db.ErrSEOModelBindingMissing), errors.Is(err, db.ErrLLMProfileNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, db.ErrSEOModelBindingConflict), errors.Is(err, db.ErrSEOModelUnavailable):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "could not access SEO model configuration")
	}
}
