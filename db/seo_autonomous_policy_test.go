package db

import "testing"

func TestSEOAutonomousModelIndependenceIncludesFallbacks(t *testing.T) {
	settings := SEOAutonomousSettings{ReviewerProfiles: []int64{2}, FinalProfiles: []int64{4}}
	models := map[string]SEOModelSnapshot{}
	for index, role := range seoContentRoles {
		models[role] = SEOModelSnapshot{Role: role, Candidates: []SEOModelCandidate{{
			SEOProfileRef: SEOProfileRef{ProfileID: int64(index + 1), ProfileRevision: 1},
			Provider:      "test", Model: "model-" + role,
		}}}
	}
	if !independentSEOModels(models, settings) {
		t.Fatal("independent profiles and models were rejected")
	}
	repair := models[SEORepairerRole]
	original := repair.Candidates[0]
	repair.Candidates = append(repair.Candidates, SEOModelCandidate{
		SEOProfileRef: SEOProfileRef{ProfileID: 9, ProfileRevision: 2},
		Provider:      "another-provider", Model: "provider/model-" + SEOContentRole,
	})
	models[SEORepairerRole] = repair
	if independentSEOModels(models, settings) {
		t.Fatal("provider prefix and profile ID disguised a repeated author model")
	}
	repair.Candidates = []SEOModelCandidate{original}
	models[SEORepairerRole] = repair
	settings.ReviewerProfiles = []int64{9}
	if independentSEOModels(models, settings) {
		t.Fatal("model outside the site's Reviewer policy was accepted")
	}
}

func TestSEOAutonomousOriginalContentRequiresCompleteVersion(t *testing.T) {
	const document = `{"response_status":200,"final_url":"https://alpha.example/old","content":{
"status":"complete","truncated":false,"metadata":{"title":"Original"},
"blocks":[{"kind":"paragraph","text":"A captured paragraph."}]}}`
	content, err := originalSEOContent([]byte(document), "https://alpha.example/old")
	if err != nil || len(content.Blocks) != 1 {
		t.Fatalf("complete original was unavailable: %v", err)
	}
	if _, err := originalSEOContent([]byte(document), "https://beta.example/old"); err == nil {
		t.Fatal("capture from a different origin accepted as the original")
	}
	incomplete := []byte(`{"response_status":200,"final_url":"https://alpha.example/old","content":{"status":"partial","truncated":true}}`)
	if _, err := originalSEOContent(incomplete, "https://alpha.example/old"); err == nil {
		t.Fatal("truncated original was accepted")
	}
}
