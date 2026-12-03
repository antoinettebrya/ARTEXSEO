package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestSEOTopicContractsBindArchivedEvidenceAndKnownPages(t *testing.T) {
	input := db.SEOWorkflowInput{Topic: &db.SEOTopicInput{
		Evidence:   []db.SEOSearchArchive{{VersionID: "keyword-archive", Status: "ready"}},
		KnownPages: []db.SEOTopicPage{{Path: "/guides/covered/", State: "managed"}},
	}}
	stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{
		Type: db.SEOTopicResearchStage, Definition: db.SEOWorkflowStageSpec{ContractVersion: db.SEOTopicContractVersion}}}
	research := `{"candidates":[{"keyword":"产品手册","long_tail_cluster":["产品详细使用指南"],"title":"产品使用手册",
"intent":"informational","relevance":"覆盖产品售后学习","recommendation":"create_new","suggested_path":"/guides/manual/",
"evidence_ids":["keyword-archive"],"coverage_paths":[],"score_basis":"扩词发现学习意图","assumptions":[]}]}`
	raw, _, err := parseSEOTopicOutput(research, stage, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseSEOTopicOutput(strings.ReplaceAll(research, "keyword-archive", "invented-archive"), stage, input); err == nil {
		t.Fatal("a model could invent an evidence version")
	}
	var results db.SEOTopicResearchResult
	if err := json.Unmarshal(raw, &results); err != nil {
		t.Fatal(err)
	}
	input.Topic.Candidates = results.Candidates
	stage.Type = db.SEOTopicQAStage
	review := `{"reviews":[{"candidate":0,"outcome":"approved","recommendation":"update_existing",
"coverage_paths":["/guides/covered/"],"duplicate_topic_id":"","reason":"现有页面已经覆盖意图，应补充内容"}]}`
	if _, _, err := parseSEOTopicOutput(review, stage, input); err != nil {
		t.Fatalf("independent QA could not recommend updating an existing page: %v", err)
	}
	if _, _, err := parseSEOTopicOutput(strings.ReplaceAll(review, "/guides/covered/", "/outside/"), stage, input); err == nil {
		t.Fatal("a review could cite a page outside the frozen site catalog")
	}
}

func TestSEOTopicEvidenceProjectionRetainsProviderRowsAndRequiredKinds(t *testing.T) {
	suggestions := db.SEOSearchArchive{SEOSearchItem: db.SEOSearchItem{Kind: "keyword_suggestions"},
		VersionID: "suggestions", Status: "ready", Version: json.RawMessage(`{
"scope":{"location_code":2156,"language_code":"zh","device":"desktop","search_engine":"google"},
"observed_at":"2026-12-03T00:00:00Z","credentials":"sensitive",
"keywords":[{"keyword":"设备使用手册","search_volume":30,"competition":0.2,"raw_private":"sensitive"}]}`)}
	projected := string(projectSEOTopicArchive(suggestions))
	for _, value := range []string{"设备使用手册", `"search_volume":30`, `"location_code":2156`} {
		if !strings.Contains(projected, value) {
			t.Fatalf("archived input lost its relevant record %q: %s", value, projected)
		}
	}
	if strings.Contains(projected, "sensitive") || strings.Contains(projected, "credentials") {
		t.Fatalf("provider request details leaked into model evidence: %s", projected)
	}
	before := db.SEOSearchArchive{SEOSearchItem: db.SEOSearchItem{Kind: "keyword_suggestions"}, Status: "empty", VersionID: "old-empty"}
	pages := db.SEOSearchArchive{SEOSearchItem: db.SEOSearchItem{Kind: "public_page"}, Status: "ready", VersionID: "catalog"}
	out := prioritizedSEOTopicArchives([]db.SEOSearchArchive{before, suggestions, pages}, []string{"keyword_suggestions", "public_page"})
	if len(out) != 3 || out[0].VersionID != "suggestions" || out[1].VersionID != "catalog" {
		t.Fatalf("required kinds could be displaced by a prior empty result: %+v", out)
	}
}
