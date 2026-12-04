package server

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/Autumn-27/artex/db"
)

const seoOverviewRoute = "GET /api/seo/v1/overview"

func (s *Server) registerSEOConsoleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/auth/seo-login", s.seoMemberLogin)
	mux.HandleFunc("POST /api/auth/seo-logout", s.seoMemberLogout)
	mux.HandleFunc(seoOverviewRoute, s.seoOverview)
	mux.HandleFunc("GET /api/seo/v1/sites", s.seoConsoleSites)
	mux.HandleFunc("POST /api/seo/v1/sites", s.registerSEOSite)
	mux.HandleFunc("GET /api/seo/v1/sites/{site}/tasks/{id}", s.getSEOSharedTask)
	mux.HandleFunc("GET /api/seo/v1/sites/{site}/collections/{kind}", s.seoConsoleCollection)
	mux.HandleFunc("GET /api/seo/v1/registry", s.seoConsoleRegistry)
	mux.HandleFunc("GET /api/seo/v1/sites/{site}/mcp", s.seoMCPView)
	mux.HandleFunc("PUT /api/seo/v1/sites/{site}/mcp", s.saveSEOMCP)
	mux.HandleFunc("POST /api/seo/v1/sites/{site}/mcp/discover", s.refreshSEOMCP)
}

func (s *Server) seoOverview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	registry := s.requireSEORegistry(w)
	if registry == nil {
		return
	}
	query := r.URL.Query()
	days := 30
	if raw := query.Get("days"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid overview date range")
			return
		}
		days = parsed
	}
	view, err := registry.pg.SEOOverview(r.Context(), seoMemberFrom(r).ID, query.Get("site"), days)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) requireSEORegistry(w http.ResponseWriter) *seoRegistry {
	if s.engine == nil || s.engine.seoRegistry == nil {
		writeErr(w, http.StatusServiceUnavailable, "SEO registry is temporarily unavailable")
		return nil
	}
	return s.engine.seoRegistry
}

func (s *Server) seoConsoleSites(w http.ResponseWriter, r *http.Request) {
	registry := s.requireSEORegistry(w)
	if registry == nil {
		return
	}
	member := seoMemberFrom(r)
	sites, err := registry.pg.SEOConsoleSites(r.Context(), member.ID)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"sites": sites, "member": member.ID != "",
		"shared_tasks_enabled": member.ID == "" && s.engine.seoPlanProvider != nil})
}

func (s *Server) seoConsoleCollection(w http.ResponseWriter, r *http.Request) {
	registry := s.requireSEORegistry(w)
	if registry == nil {
		return
	}
	rows, err := registry.pg.SEOConsoleRows(r.Context(), r.PathValue("site"), seoMemberFrom(r).ID, r.PathValue("kind"))
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"rows": rows})
}

type seoAgentView struct {
	Key         string   `json:"key"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Role        string   `json:"role"`
	Skills      []string `json:"skills"`
	Tools       []string `json:"tools"`
	Enabled     bool     `json:"enabled"`
	ModelBound  bool     `json:"model_bound"`
}

type seoSkillView struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Agents      []string `json:"agents"`
}

type seoToolView struct {
	seoToolContract
	Input      map[string]any `json:"input_schema"`
	Permission string         `json:"permission"`
	Cost       string         `json:"cost"`
	Idempotent bool           `json:"idempotent"`
	Failure    string         `json:"failure"`
}

func (s *Server) seoConsoleRegistry(w http.ResponseWriter, req *http.Request) {
	r := s.requireSEORegistry(w)
	if r == nil {
		return
	}
	loaded, err := loadSkillsConfined(r.skillDir)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "SEO skills directory is unavailable")
		return
	}
	bindings, err := r.pg.SEOModelBindings(req.Context())
	if err != nil {
		writeSEOModelError(w, err)
		return
	}
	roles := []seoAgentView{}
	skills := []seoSkillView{}
	indices := map[string]int{}
	tools := []seoToolView{}
	for _, spec := range seoTools {
		if r.toolBound(spec.Key, db.SEOPlanningRole) {
			tools = append(tools, seoToolView{seoToolContract: spec, Input: seoEmptyInputSchema(), Permission: "site:read",
				Cost: "No model tokens. The MCP tool uses only the configured read endpoint.", Idempotent: true,
				Failure: "Unavailable evidence is recorded. A missing required local source stops the plan."})
		}
	}
	for _, spec := range seoAgents {
		a, err := r.pg.SEOAgent(req.Context(), spec.Key)
		if err != nil {
			writeSEOTaskError(w, err)
			return
		}
		if a == nil || a.Role != spec.Role {
			continue
		}
		visible, err := r.skillsFor(a, spec.Skills, loaded)
		if err != nil {
			writeSEOTaskError(w, err)
			return
		}
		role := seoAgentView{Key: a.Key, Name: a.Name, Description: a.Description, Role: a.Role,
			Skills: []string{}, Tools: []string{}, Enabled: spec.Enabled && a.Enabled && s.engine.seoPlanProvider != nil,
			ModelBound: slices.ContainsFunc(bindings, func(b db.SEOModelBinding) bool { return b.Role == a.Key })}
		for _, sk := range visible.List() {
			role.Skills = append(role.Skills, sk.Name)
			i, ok := indices[sk.Name]
			if !ok {
				i = len(skills)
				indices[sk.Name] = i
				skills = append(skills, seoSkillView{Name: sk.Name, Description: sk.Description})
			}
			skills[i].Agents = append(skills[i].Agents, a.Key)
		}
		if a.Key == db.SEOPlanningRole {
			for _, tool := range tools {
				role.Tools = append(role.Tools, tool.Key)
			}
			role.Enabled = role.Enabled && role.ModelBound && slices.Contains(role.Skills, seoPlanningSkill) &&
				slices.Contains(role.Tools, seoReadProfile) && slices.Contains(role.Tools, seoReadPages)
		}
		roles = append(roles, role)
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": roles, "skills": skills, "tools": tools})
}
