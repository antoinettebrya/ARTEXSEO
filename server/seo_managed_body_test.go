package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func TestSEOManagedEditorialContractBindsSlotsFieldsAndEvidence(t *testing.T) {
	const source = `<!-- wp:paragraph -->
<p>保留<a href="/existing/">原链接</a>和<strong>原有强调</strong>。</p>
<!-- /wp:paragraph -->

<!-- wp:custom/sidebar -->
<div class="recommendation">保留自定义区块</div>
<!-- /wp:custom/sidebar -->`
	original := wpManagedCapturedSource(wordpress.ReleaseFields{Content: source, Title: "原始标题", Status: "publish"})
	if !original.UsesManagedWordPressBody() || len(original.ManagedBody.Slots) != 2 ||
		original.ManagedBody.Slots[1].Kind != "protected" {
		t.Fatalf("capture lost the source identity or protected slot: %+v", original)
	}
	spec := db.SEOWorkflowStageSpec{ContractVersion: db.SEOManagedEditorialContract}
	stage := db.SEOClaimedWorkflowStage{SEOWorkflowStage: db.SEOWorkflowStage{Definition: spec}}
	stage.Type = "write"
	input := db.SEOWorkflowInput{Definition: spec, SEOTaskDetails: db.SEOTaskDetails{Scope: db.SEOTaskScope{Paths: []string{"/article/", "/related/"}}},
		Editorial: &db.SEOEditorialInput{Mode: "update", TargetPath: "/article/", Original: original,
			ManagedFields: []string{"body"}, Sources: []db.SEOEditorialSource{{ID: "source-1"}}}}
	html := `保留<a href="/existing/">原链接</a>，补充<a href="/related/">资料</a>。`
	draft := map[string]any{
		"brief": "修正已核实的信息", "title": original.Title, "h1": original.Title, "description": "页面说明",
		"citations":       []map[string]string{{"claim": "来源有效", "evidence_id": "source-1"}},
		"keyword_cluster": []string{"相关资料"}, "search_intent": "informational", "schema_suggestions": []string{},
		"page_issues": []string{"缺少参考资料"}, "intent_gaps": []string{}, "preserved": []string{"原链接"},
		"repair_targets": []string{"加入相关资料"}, "expected_benefits": []string{}, "risks": []string{},
	}
	update := db.SEOManagedBodyUpdate{Contract: db.SEOManagedBodyUpdateContract, SourceHash: original.WordPressBodyHash,
		Edits: []wordpress.ManagedBodyEdit{{ID: original.ManagedBody.Slots[0].ID, HTML: html}}}
	parse := func(t *testing.T, want bool) *db.SEOManagedBodyUpdate {
		t.Helper()
		draft["managed_body_update"] = update
		raw, err := json.Marshal(draft)
		if err != nil {
			t.Fatal(err)
		}
		encoded, _, err := parseEditorialOutput(string(raw), stage, input)
		if (err == nil) != want {
			t.Fatalf("validation returned %v, expected valid=%v", err, want)
		}
		var parsed db.SEOArticleDraft
		if want && json.Unmarshal(encoded, &parsed) != nil {
			t.Fatal("cannot read back the validated proposal")
		}
		return parsed.ManagedUpdate
	}
	parsed := parse(t, true)
	compiled, err := wordpress.ApplyManagedBody(source, parsed.Edits)
	if err != nil || !strings.Contains(compiled, html) || !strings.HasSuffix(compiled, `<!-- wp:custom/sidebar -->
<div class="recommendation">保留自定义区块</div>
<!-- /wp:custom/sidebar -->`) {
		t.Fatalf("compiled body replaced protected bytes: %q %v", compiled, err)
	}
	for _, kind := range []string{"review", "final_qa"} {
		if prompt := strings.Join(editorialSystemPrompt(kind, spec.ContractVersion), " "); !strings.Contains(prompt, "prior.draft.managed_body_update") {
			t.Fatalf("independent %s lacks the managed-source contract", kind)
		}
	}
	update.SourceHash = wordpress.Hash([]byte("stale"))
	parse(t, false)
	update.SourceHash = original.WordPressBodyHash
	update.Edits[0].ID = original.ManagedBody.Slots[1].ID
	parse(t, false)
	update.Edits[0].ID = original.ManagedBody.Slots[0].ID
	update.Edits[0].HTML = `<a href="/out-of-scope/">范围外链接</a>`
	parse(t, false)
	update.Edits = []wordpress.ManagedBodyEdit{}
	draft["title"], draft["h1"] = "超出字段授权的标题", "超出字段授权的标题"
	parse(t, false)
	draft["title"], draft["h1"] = original.Title, original.Title
	parse(t, true)
}
