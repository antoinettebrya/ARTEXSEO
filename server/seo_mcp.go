package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/mcphttp"
)

const seoMCPSummaryTool = "seo_read_site_summary"

func seoMCPToolName(server string) string {
	return mcphttp.ToolName(server, seoMCPSummaryTool)
}

func validSEOEndpoint(origin, endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && len(endpoint) <= 512 && u.Scheme == "https" && u.User == nil &&
		u.Host != "" && u.Path != "" && u.RawPath == "" && !u.ForceQuery && u.RawQuery == "" &&
		u.Fragment == "" && endpoint == u.String() && "https://"+strings.ToLower(u.Host) == origin
}

type seoMCPStatus struct {
	Endpoint  string     `json:"endpoint,omitempty"`
	Enabled   bool       `json:"enabled"`
	Available bool       `json:"available"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	Tool      string     `json:"tool,omitempty"`
}

func (s *Server) seoMCPView(w http.ResponseWriter, req *http.Request) {
	r := s.requireSEORegistry(w)
	if r == nil {
		return
	}
	site, err := r.pg.SEOConsoleSite(req.Context(), req.PathValue("site"), "")
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	m, err := r.pg.SEOMCP(req.Context(), site.ID, seoMCPSummaryTool, false)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	status := seoMCPStatus{}
	if m != nil {
		status = seoMCPStatus{Endpoint: m.URL, Enabled: m.Enabled, CheckedAt: m.LastConnectAt,
			Available: m.Enabled && m.Approved && validSEOEndpoint(site.Origin, m.URL)}
		if status.Available {
			status.Tool = seoMCPSummaryTool
		}
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) saveSEOMCP(w http.ResponseWriter, req *http.Request) {
	r := s.requireSEORegistry(w)
	if r == nil {
		return
	}
	var input struct {
		Endpoint string  `json:"endpoint"`
		Enabled  bool    `json:"enabled"`
		Token    *string `json:"token"`
	}
	if !decodeSEORequest(w, req, &input) {
		return
	}
	site, err := r.pg.SEOConsoleSite(req.Context(), req.PathValue("site"), "")
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if !validSEOEndpoint(site.Origin, input.Endpoint) || (input.Token != nil &&
		(len(*input.Token) > 4096 || strings.ContainsFunc(*input.Token, func(c rune) bool {
			return unicode.IsControl(c) || unicode.IsSpace(c)
		}))) {
		writeErr(w, http.StatusBadRequest, "provide a same-origin HTTPS MCP endpoint and valid bearer token")
		return
	}
	digest := sha256.Sum256([]byte(site.ID))
	name := "seo_" + hex.EncodeToString(digest[:8])
	if err := r.pg.SaveSEOMCP(req.Context(), site.ID, site.Origin, name, input.Endpoint, seoMCPSummaryTool, input.Enabled, input.Token); err != nil {
		writeSEOTaskError(w, err)
		return
	}
	s.seoMCPView(w, req)
}

func (s *Server) refreshSEOMCP(w http.ResponseWriter, req *http.Request) {
	r := s.requireSEORegistry(w)
	if r == nil {
		return
	}
	site, err := r.pg.SEOConsoleSite(req.Context(), req.PathValue("site"), "")
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	m, err := r.pg.SEOMCP(req.Context(), site.ID, seoMCPSummaryTool, true)
	if err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if m == nil || !m.Enabled || site.Status != "active" || !validSEOEndpoint(site.Origin, m.URL) {
		writeSEOTaskError(w, db.ErrSEOTaskInactive)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	var approved []db.MCPTool
	if client, err := r.connect(ctx, &m.MCPServer); err == nil {
		tools, err := client.Tools(ctx)
		_ = client.Close()
		if err == nil {
			for _, tool := range tools {
				if tool.Name() == seoMCPToolName(m.Name) && approvalSchema(tool.InputSchema()) {
					approved = append(approved, db.MCPTool{Name: tool.Name(), Description: "Read page status for approved paths."})
				}
			}
		}
	}
	failure := ""
	if len(approved) != 1 {
		approved, failure = nil, "approved SEO summary capability is unavailable"
	}
	if err := r.pg.SaveSEOMCPDiscovery(req.Context(), m, approved, failure); err != nil {
		writeSEOTaskError(w, err)
		return
	}
	if failure != "" {
		writeErr(w, http.StatusBadGateway, failure)
		return
	}
	s.seoMCPView(w, req)
}

func approvalSchema(schema map[string]any) bool {
	if schema["type"] != "object" {
		return false
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return false
	}
	id, _ := props["site_id"].(map[string]any)
	paths, _ := props["paths"].(map[string]any)
	item, _ := paths["items"].(map[string]any)
	return id["type"] == "string" && paths["type"] == "array" && item["type"] == "string"
}

type seoMCPSummary struct {
	SiteID string `json:"site_id"`
	Origin string `json:"origin"`
	Pages  []struct {
		Path       string `json:"path"`
		StatusCode int    `json:"status_code"`
	} `json:"pages"`
}

func (r *seoRegistry) readMCPSummary(ctx context.Context, connection *db.SEOSiteMCP, stage db.SEOTaskStage) (seoMCPSummary, error) {
	var summary seoMCPSummary
	// Read authorization again before dialing so a changed connection cannot
	// reuse discovery or credentials from an earlier revision.
	current, err := r.pg.SEOMCP(ctx, stage.SiteID, seoMCPSummaryTool, true)
	if err != nil || current == nil || current.ID != connection.ID || current.Revision != connection.Revision ||
		!current.Enabled || !current.Approved || !validSEOEndpoint(stage.Scope.Origin, current.URL) {
		return summary, db.ErrSEOTaskInactive
	}
	conn, err := r.connect(ctx, &current.MCPServer)
	if err != nil {
		return summary, err
	}
	defer conn.Close()
	caller, ok := conn.(interface {
		Call(context.Context, string, any) (string, error)
	})
	if !ok {
		return summary, db.ErrSEOTaskInactive
	}
	raw, err := caller.Call(ctx, seoMCPSummaryTool, map[string]any{"site_id": stage.SiteID, "paths": stage.Scope.Paths})
	if err != nil {
		return summary, err
	}
	if len(raw) > 4096 {
		return summary, errors.New("SEO MCP summary is too large")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&summary); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF ||
		summary.SiteID != stage.SiteID || summary.Origin != stage.Scope.Origin || summary.Pages == nil ||
		len(summary.Pages) > len(stage.Scope.Paths) {
		return seoMCPSummary{}, errors.New("invalid SEO MCP summary")
	}
	seen := map[string]bool{}
	for _, page := range summary.Pages {
		if !slices.Contains(stage.Scope.Paths, page.Path) || seen[page.Path] || page.StatusCode < 100 || page.StatusCode > 599 {
			return seoMCPSummary{}, errors.New("SEO MCP summary is outside the task scope")
		}
		seen[page.Path] = true
	}
	return summary, nil
}
