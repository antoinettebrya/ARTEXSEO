package server

import (
	"errors"
	"net/http"
)

var errLegacyTaskReadOnly = errors.New("legacy tasks are read-only")

// seoProductAPI checks the route matched by ServeMux, including its method.
// Only explicitly enabled endpoints reach their handler in the SEO product.
// Requests without a route keep the mux's normal 404/405 responses.
func seoProductAPI(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := mux.Handler(r)
		if seoMemberFrom(r).ID != "" && !seoMemberRoute(pattern) {
			writeErr(w, http.StatusForbidden, "this route requires the workspace operator")
			return
		}
		if pattern != "" && !seoProductRoute(pattern) {
			writeErr(w, http.StatusGone, "this endpoint is retired in the SEO product")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func seoMemberRoute(pattern string) bool {
	if wpMemberRoute(pattern) || seoAutonomousRoute(pattern) {
		return true
	}
	switch pattern {
	case seoOverviewRoute, "GET /api/seo/v1/sites",
		"GET /api/seo/v1/sites/{site}/collections/{kind}",
		"GET /api/seo/v1/sites/{site}/tasks/{id}":
		return true
	default:
		return false
	}
}

func seoProductRoute(pattern string) bool {
	if wpMemberRoute(pattern) || seoAutonomousRoute(pattern) || pattern == "PUT "+wpRoute || pattern == "POST "+wpRoute+"/disable" || pattern == "POST "+wpRoute+"/discover" {
		return true
	}
	switch pattern {
	// Shared infrastructure.
	case "GET /api/auth/status", "POST /api/auth/init",
		"POST /api/auth/login", "POST /api/auth/change-password",
		"POST /api/auth/seo-login", "POST /api/auth/seo-logout",
		"GET /api/health", "GET /api/ready", "GET /api/stats",
		"GET /api/logs", "GET /api/logs/history", "GET /api/logs/stream",
		"GET /api/settings", "PUT /api/settings":
		return true
	// Shared model management and usage.
	case "GET /api/llm", "POST /api/llm", "POST /api/llm/test",
		"GET /api/llm/profiles", "POST /api/llm/profiles", "DELETE /api/llm/profiles/{id}",
		"POST /api/llm/profiles/active", "POST /api/llm/profiles/{id}/seo-revoke",
		"GET /api/llm/retry-policy", "POST /api/llm/retry-policy",
		"GET /api/llm/pool", "POST /api/llm/pool/reset", "POST /api/llm/models",
		"GET /api/llm/records", "GET /api/llm/records/{id}",
		"GET /api/llm/records/tasks", "GET /api/llm/records/by-model", "GET /api/llm/context/summary",
		"GET /api/tokens/daily", "GET /api/tokens/conversations", "GET /api/tokens/usage":
		return true
	// SEO role bindings and site-scoped tasks. Their registration and per-site checks still apply.
	case "GET /api/seo/v1/model-bindings", "PUT /api/seo/v1/model-bindings/{role}",
		"POST /api/seo/v1/model-bindings/{role}/snapshot",
		seoOverviewRoute, "GET /api/seo/v1/sites", "POST /api/seo/v1/sites", "POST /api/seo/v1/tasks",
		"GET /api/seo/v1/sites/{site}/tasks/{id}", "POST /api/seo/v1/sites/{site}/tasks/{id}/control",
		"GET /api/seo/v1/sites/{site}/collections/{kind}", "GET /api/seo/v1/registry",
		"GET /api/seo/v1/sites/{site}/mcp", "PUT /api/seo/v1/sites/{site}/mcp", "POST /api/seo/v1/sites/{site}/mcp/discover":
		return true
	// Read-only task and audit history, behind the shared authentication middleware.
	case "GET /api/tasks", "GET /api/tasks/{id}", "GET /api/task-categories", "GET /api/task-templates",
		"GET /api/tasks/{id}/goals", "GET /api/tasks/{id}/constraints", "GET /api/tasks/{id}/scope",
		"GET /api/tasks/{id}/outcome", "GET /api/tasks/{id}/lessons",
		"GET /api/task-archives", "GET /api/task-archives/{id}",
		"GET /api/companies", "GET /api/companies/{id}",
		"GET /api/exploration/findings", "GET /api/exploration/findings/{id}",
		"GET /api/exploration/intents", "GET /api/exploration/activity", "GET /api/exploration/activity/history",
		"GET /api/exploration/activity/{seq}", "GET /api/exploration/main-sessions", "GET /api/exploration/tokens",
		"GET /api/audit", "GET /api/intercept/pending", "GET /api/intercept/pending/{id}",
		"GET /api/intercept/history", "GET /api/intercept/history/{id}",
		"GET /api/conversations", "GET /api/conversations/{id}/messages",
		"GET /api/conversations/{id}/messages/{seq}":
		return true
	default:
		return false
	}
}
