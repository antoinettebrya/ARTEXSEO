package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOSiteScopePreserves512PathsThroughConsoleAndPolicies(t *testing.T) {
	site := db.SEOSite{ID: "scope-fixture", Name: "Scope", Origin: "https://catalog.example",
		Language: "zh-cn", Pages: []string{"/"}}
	for i := 1; i < 512; i++ {
		site.Pages = append(site.Pages, fmt.Sprintf("/%03d-%s", i, strings.Repeat("x", 156)))
	}
	f := newSEOImageWorkflowTestForSite(t, seoImageWorkflowCase{}, site, site.Pages[511])
	var console struct {
		Sites []db.SEOConsoleSite `json:"sites"`
	}
	if err := json.Unmarshal(f.call(http.MethodGet, "/api/seo/v1/sites", nil, "", http.StatusOK), &console); err != nil {
		t.Fatal(err)
	}
	if len(console.Sites) != 1 || !slices.Equal(console.Sites[0].Paths, site.Pages) {
		t.Fatalf("console lost one or more of the %d registered paths", len(site.Pages))
	}
	content := db.SEOAutonomousPolicyChange{Enabled: true, Revision: 1, Settings: db.SEOAutonomousSettings{
		AllowedContentTypes: []string{"article"}, AllowedPaths: site.Pages, AllowedActions: []string{"create_body_draft"},
		AllowedLanguages: []string{"zh-cn"}, MaxDailyProposals: 3, MaxDailyOperations: 3,
		MaxTaskTokens: 220000, MaxDailyTokens: 450000,
	}}
	var savedContent db.SEOAutonomousPolicy
	if err := json.Unmarshal(f.call(http.MethodPut, f.autonomous()+"/policy", content, "", http.StatusOK), &savedContent); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(savedContent.Settings.AllowedPaths, site.Pages) {
		t.Fatal("content policy lost approved site paths")
	}
	release := db.SEOReleasePolicyChange{Revision: 1, Settings: db.SEOReleaseSettings{
		Enabled: true, Types: []string{"post"}, Paths: site.Pages[1:], Statuses: []string{"publish"},
		Actions: []string{wordpress.PublishDraft}, DailyPublishes: 1, DailyOperations: 3,
		TaskTokens: 220000, DailyTokens: 450000, AICostMode: db.SEOAIQualityCompletion,
		FinalQA: true, IndependentModels: true, Readback: true,
	}}
	var savedRelease db.SEOReleasePolicy
	if err := json.Unmarshal(f.call(http.MethodPut, f.autonomous()+"/release-policy", release, "", http.StatusOK), &savedRelease); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(savedRelease.Paths, site.Pages[1:]) {
		t.Fatal("release policy lost approved exact paths")
	}
	release.Revision = savedRelease.Revision
	release.Settings.Paths = []string{"/outside-policy"}
	f.call(http.MethodPut, f.autonomous()+"/release-policy", release, "", http.StatusBadRequest)
}
