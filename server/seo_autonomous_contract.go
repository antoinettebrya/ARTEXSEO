package server

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/internal/seoimage"
	"github.com/Autumn-27/artex/internal/wordpress"
)

func editorialArray(max int, items map[string]any) map[string]any {
	return map[string]any{"type": "array", "maxItems": max, "items": items}
}

var editorialCitationSchema = specialistObject(map[string]any{
	"claim": specialistText(320), "evidence_id": specialistText(128),
})

var editorialDraftSchema = specialistObject(map[string]any{
	"brief": specialistText(800), "title": specialistText(140), "description": specialistText(260), "h1": specialistText(160),
	"sections": editorialArray(12, specialistObject(map[string]any{
		"level": map[string]any{"type": "integer", "enum": []int{2, 3}}, "heading": specialistText(160),
		"paragraphs": editorialArray(6, specialistText(1400)),
	})),
	"faq":                editorialArray(6, specialistObject(map[string]any{"question": specialistText(180), "answer": specialistText(600)})),
	"citations":          editorialArray(20, editorialCitationSchema),
	"links":              editorialArray(8, specialistObject(map[string]any{"path": specialistText(256), "anchor": specialistText(140)})),
	"keyword_cluster":    editorialArray(12, specialistText(120)),
	"search_intent":      specialistChoice("informational", "navigational", "commercial", "transactional", "mixed"),
	"schema_suggestions": editorialArray(4, specialistChoice("Article", "BlogPosting", "FAQPage", "BreadcrumbList")),
	"image_brief":        specialistObject(map[string]any{"purpose": specialistText(280), "alt": specialistText(125)}),
	"page_issues":        editorialArray(8, specialistText(220)), "intent_gaps": editorialArray(8, specialistText(220)),
	"preserved": editorialArray(8, specialistText(220)), "repair_targets": editorialArray(8, specialistText(220)),
	"expected_benefits": editorialArray(6, specialistText(220)), "risks": editorialArray(8, specialistText(220)),
})

var imageEditorialDraftSchema = func() map[string]any {
	fields := maps.Clone(editorialDraftSchema["properties"].(map[string]any))
	delete(fields, "image_brief")
	optionalText := func(max int) map[string]any {
		return map[string]any{"type": "string", "maxLength": max}
	}
	inline := specialistObject(map[string]any{
		"text": specialistText(1400), "href": optionalText(256), "emphasis": specialistChoice("", "strong", "em"),
	})
	inline["required"] = []any{"text"}
	node := specialistObject(map[string]any{
		"id": specialistText(32), "kind": specialistChoice("paragraph", "heading", "list"),
		"level":   map[string]any{"type": "integer", "enum": []int{0, 2, 3}},
		"inlines": editorialArray(24, inline), "ordered": map[string]any{"type": "boolean"},
		"items": editorialArray(12, editorialArray(24, inline)),
	})
	node["required"] = []any{"id", "kind"}
	fields["body_v2"] = specialistObject(map[string]any{
		"contract": specialistChoice(seoimage.BodyVersion), "nodes": editorialArray(128, node),
	})
	fields["image_plan_contract"] = specialistChoice(seoimage.PlanVersion)
	fields["images"] = editorialArray(8, specialistObject(map[string]any{
		"id": specialistText(32), "purpose": specialistText(280),
		"aspect_ratio": specialistChoice("1:1", "4:3", "3:2", "16:9", "9:16", "flexible"),
		"usage":        specialistChoice("informative", "decorative"), "alt": optionalText(125), "after": optionalText(32),
		"featured": map[string]any{"type": "boolean"}, "required": map[string]any{"type": "boolean"},
	}))
	return specialistObject(fields)
}()

var editorialReviewSchema = buildEditorialReviewSchema(false)
var editorialFinalSchema = buildEditorialReviewSchema(true)

func buildEditorialReviewSchema(final bool) map[string]any {
	dimensions := map[string]any{}
	for _, dimension := range db.SEOQADimensions() {
		dimensions[dimension] = specialistChoice("passed", "conditional", "rejected")
	}
	status := specialistChoice("passed", "conditional", "rejected")
	if final {
		status = specialistChoice("passed", "blocked", "rejected")
	}
	return specialistObject(map[string]any{
		"overall_status": status, "dimension_results": specialistObject(dimensions),
		"blocking_issues": editorialArray(20, specialistObject(map[string]any{
			"dimension": specialistChoice(db.SEOQADimensions()...), "location": specialistText(160), "problem": specialistText(380),
		})),
		"verified_facts": editorialArray(20, editorialCitationSchema),
		"warnings":       editorialArray(12, specialistText(280)), "unsupported_claims": editorialArray(20, specialistText(320)),
		"source_gaps": editorialArray(12, specialistText(280)), "repair_instructions": editorialArray(12, specialistText(360)),
	})
}

func editorialMetadataSchema(schema map[string]any) map[string]any {
	fields := maps.Clone(schema["properties"].(map[string]any))
	fields["seo_title"] = specialistText(140)
	fields["meta_description"] = specialistText(260)
	out := maps.Clone(schema)
	out["properties"] = fields
	keys := append(slices.Clone(schema["required"].([]any)), "seo_title", "meta_description")
	out["required"] = keys
	return out
}

func editorialMetadataPrompt(schema map[string]any, text, kind string, enabled bool) (map[string]any, string) {
	if !enabled {
		return schema, text
	}
	if kind == "write" || kind == "repair" {
		return editorialMetadataSchema(schema), text + " Supply independent seo_title and meta_description fields under the frozen SEO output capability. The title field is the native article title and description is the editorial summary. Use plain text that accurately reflects the final article and its search intent."
	}
	return schema, text + " Independently review prior.draft.seo_title, prior.draft.meta_description and the frozen adapter. Check language against editorial.language. Check the fields against the article, target page, search intent and cited evidence. Report violations in technical_consistency."
}

func editorialSystemPrompt(kind string, version int) []string {
	metadata := db.SEOEditorialHasMetadata(version)
	boundary := workflowBoundary
	if metadata {
		boundary = workflowReadOnlyBoundary + " Use the frozen editorial.language for editorial prose, including seo_title and meta_description. Return a single JSON object without Markdown."
	}
	version = db.SEOEditorialBase(version)
	var text string
	var schema map[string]any
	switch kind {
	case "write":
		schema = editorialDraftSchema
		text = "Write the full article in the editorial language. Ground claims in the supplied source IDs. Keep the brief, proposed text, suggestions, and uncertainty distinct. For updates, examine the full original and identify problems, gaps, what to preserve, and what to change."
	case "repair":
		schema = editorialDraftSchema
		text = "Return a complete replacement draft. Resolve the blocking issues and review instructions against the same captured evidence. Preserve supported material and add citations only from supplied sources. Keep the revision within the approved target."
	case "review":
		schema = editorialReviewSchema
		text = "Independently review the entire draft and source evidence. Check each dimension. Report blockers with locations and actionable repair instructions. Pass only when every check passes, every cited claim is independently supported, and there are no unsupported claims or gaps."
	case "final_qa":
		schema = editorialFinalSchema
		text = "Independently recheck the entire final draft, frozen sources, original page and the changes. Use earlier issues only as test cases. Verify every cited claim, review each dimension, and block when evidence, originality or quality is insufficient. Return your own verdict."
	}
	if version == db.SEOImageEditorialContract {
		if kind == "write" || kind == "repair" {
			schema = imageEditorialDraftSchema
			text += " Use SEOArticleBody@2 and SEOImages@1. Keep the same headings and paragraph text in sections and body_v2. Use distinct node IDs and anchor images after specific nodes, or leave after empty for a featured-only image. Create exactly editorial.image_count plans. Follow the frozen image_policy usage and purpose_guidance where provided. Use scoped relative links and typed emphasis or lists where useful. In fixed slots use plain text only. Original protected blocks are read-only."
		} else {
			text += " Review the full body_v2 and images plan for source fidelity, site scope, intended position, accessibility, and fit with the frozen image policy and protected list, alt and caption context. Judge the plan before images are generated."
		}
	}
	if version == db.SEOManagedEditorialContract {
		if kind == "write" || kind == "repair" {
			schema = managedEditorialDraftSchema
			text = "根据已归档问题提出目标 WordPress 页面的最小修复。managed_body_update 使用冻结的 source_content_sha256 与 original.managed_body.slots 中的 ID。只改动 managed_fields 授权字段，title 与 h1 相同。repair_fields 为 true 时使用 SEOManagedWordPressUpdate@2，补齐缺失的图片 alt，用 level 修改现有标题层级，补全、替换或移除失效链接。新增链接仅引用 managed_link_targets 中的完整站内路径，这些页面是只读引用。保留原有图片来源、保护块、未授权字段和有效已有链接。repair_fields 未启用时使用 SEOManagedWordPressUpdate@1 并保持原层级与旧范围。不能安全修复时保留原始内容，返回空 edits 和原题。每次修复均以同一冻结原文为基线。"
		} else {
			text += " 从 original.managed_body 和 prior.draft.managed_body_update 重建拟修改的页面。逐一核对原始问题、图片来源与 Alt、标题层级、链接目标和保留项。新增链接必须匹配引用证据，同一发布只涉及目标页。保留未修复原因，不得把空提案视为修复成功。"
		}
		schema, text = editorialMetadataPrompt(schema, text, kind, metadata)
		body, _ := json.Marshal(schema)
		return []string{boundary, text, "Return the single JSON object below, up to 14 KB. Cite IDs supplied in the input.", string(body)}
	}
	schema, text = editorialMetadataPrompt(schema, text, kind, metadata)
	body, _ := json.Marshal(schema)
	return []string{boundary, text, "Keep the same ordered paragraph, H2 and H3 slots in original.blocks when preserve_wordpress_slots is true, or when a legacy original has wordpress_body_sha256 and omits wordpress_edit_mode. Rewrite text within those slots. The publishing system retains existing lists, images and separators.",
		"Return only the JSON object below. Use plain text, up to 14 KB. Never invent facts, experience, observations, traffic, or source IDs. Distinguish observed evidence from expected benefits.", string(body)}
}

func parseEditorialOutput(raw string, stage db.SEOClaimedWorkflowStage, input db.SEOWorkflowInput) (json.RawMessage, bool, error) {
	if input.Editorial == nil || len(input.Editorial.Sources) == 0 {
		return nil, false, db.ErrSEOContentSource
	}
	if stage.Type == "write" || stage.Type == "repair" {
		var draft db.SEOArticleDraft
		schema := editorialDraftSchema
		version := stage.Definition.ContractVersion
		switch db.SEOEditorialBase(version) {
		case db.SEOImageEditorialContract:
			schema = imageEditorialDraftSchema
		case db.SEOManagedEditorialContract:
			schema = managedEditorialDraftSchema
		}
		if db.SEOEditorialHasMetadata(version) {
			schema = editorialMetadataSchema(schema)
		}
		if err := decodeWorkflowContract(raw, schema, &draft); err != nil {
			return nil, false, err
		}
		if !validEditorialDraft(draft, input) {
			return nil, false, db.ErrSEOWorkflowPlan
		}
		if db.SEOEditorialHasMetadata(version) {
			draft.SEOAdapter, draft.SEOAdapterVersion = input.Editorial.SEOAdapter, input.Editorial.SEOAdapterVersion
		}
		body, err := json.Marshal(draft)
		return body, false, err
	}
	if stage.Type != "review" && stage.Type != "final_qa" || input.Editorial.Prior == nil {
		return nil, false, db.ErrSEOWorkflowPlan
	}
	schema := editorialReviewSchema
	if stage.Type == "final_qa" {
		schema = editorialFinalSchema
	}
	var report db.SEOArticleReview
	if err := decodeWorkflowContract(raw, schema, &report); err != nil {
		return nil, false, err
	}
	if !validEditorialReview(report, input.Editorial.Prior.Draft, stage.Type == "final_qa") {
		return nil, false, db.ErrSEOWorkflowPlan
	}
	body, err := json.Marshal(report)
	return body, false, err
}

func editorialText(text string, limit int) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= limit && !strings.ContainsRune(text, '<') &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' })
}

func editorialList(items []string, minItems, maxItems, limit int) bool {
	return len(items) >= minItems && len(items) <= maxItems &&
		!slices.ContainsFunc(items, func(item string) bool { return !editorialText(item, limit) })
}

func validEditorialDraft(d db.SEOArticleDraft, input db.SEOWorkflowInput) bool {
	if db.SEOEditorialHasMetadata(input.Definition.ContractVersion) &&
		(input.Editorial.SEOAdapter != wordpress.BridgeNativeSEO || !wordpress.ValidHash(input.Editorial.SEOAdapterVersion) ||
			d.SEOTitle == "" || d.MetaDescription == "" || !wordpress.ValidSEOText(d.SEOTitle, 140) || !wordpress.ValidSEOText(d.MetaDescription, 260)) {
		return false
	}
	if !editorialText(d.Brief, 800) || !editorialText(d.Title, 140) || !editorialText(d.Description, 260) || !editorialText(d.H1, 160) ||
		len(d.FAQ) > 6 || len(d.Citations) < 1 || len(d.Citations) > 20 ||
		len(d.Links) > 8 ||
		!editorialList(d.Keywords, 1, 12, 120) || !slices.Contains([]string{"informational", "navigational", "commercial", "transactional", "mixed"}, d.Intent) {
		return false
	}
	if db.SEOEditorialBase(input.Definition.ContractVersion) == db.SEOManagedEditorialContract {
		if !validManagedEditorialDraft(d, input) {
			return false
		}
	} else {
		if d.ManagedUpdate != nil || len(d.Sections) < 2 || len(d.Sections) > 12 || d.Sections[0].Level != 2 ||
			!validEditorialImages(d, input) {
			return false
		}
	}
	for _, section := range d.Sections {
		if (section.Level != 2 && section.Level != 3) || !editorialText(section.Heading, 160) || !editorialList(section.Paragraphs, 1, 6, 1400) {
			return false
		}
	}
	for _, faq := range d.FAQ {
		if !editorialText(faq.Question, 180) || !editorialText(faq.Answer, 600) {
			return false
		}
	}
	seen := map[db.SEOArticleCitation]bool{}
	for _, citation := range d.Citations {
		if seen[citation] || !editorialText(citation.Claim, 320) ||
			!slices.ContainsFunc(input.Editorial.Sources, func(source db.SEOEditorialSource) bool { return source.ID == citation.EvidenceID }) {
			return false
		}
		seen[citation] = true
	}
	linked := map[string]bool{}
	for _, link := range d.Links {
		if linked[link.Path] || link.Path == input.Editorial.TargetPath || !slices.Contains(input.Scope.Paths, link.Path) || !editorialText(link.Anchor, 140) {
			return false
		}
		linked[link.Path] = true
	}
	if len(d.Schema) > 4 || slices.ContainsFunc(d.Schema, func(s string) bool {
		return !slices.Contains([]string{"Article", "BlogPosting", "FAQPage", "BreadcrumbList"}, s)
	}) {
		return false
	}
	for _, list := range [][]string{d.PageIssues, d.IntentGaps, d.Preserved, d.RepairTargets, d.ExpectedBenefits, d.Risks} {
		if !editorialList(list, 0, 8, 220) {
			return false
		}
	}
	if input.Editorial.Mode == "update" && (len(d.PageIssues) == 0 || len(d.Preserved) == 0 || len(d.RepairTargets) == 0) {
		return false
	}
	if original := input.Editorial.Original; original.KeepsWordPressSlots() {
		blocks := wpReleaseDraftBlocks(d)
		if len(blocks) != len(original.Blocks) {
			return false
		}
		for i, old := range original.Blocks {
			if blocks[i].Kind != old.Kind || blocks[i].Level != old.HeadingLevel {
				return false
			}
		}
	}
	return true
}

func validEditorialImages(d db.SEOArticleDraft, input db.SEOWorkflowInput) bool {
	if db.SEOEditorialBase(input.Definition.ContractVersion) != db.SEOImageEditorialContract {
		return d.Body == nil && d.ImagePlanContract == "" && d.Images == nil &&
			editorialText(d.Image.Purpose, 280) && editorialText(d.Image.Alt, 125)
	}
	policy, count := input.Editorial.ImagePolicy, input.Editorial.ImageCount
	if policy == nil || count == nil || *count < 0 || *count > policy.MaxAssets || d.Body == nil ||
		d.ImagePlanContract != seoimage.PlanVersion || !wpValidateBodySpine(d) ||
		input.Editorial.Original.KeepsWordPressSlots() && !seoimage.FixedSpine(*d.Body) {
		return false
	}
	maxFeatured := 0
	if policy.AllowFeatured {
		maxFeatured = 1
	}
	bodyUses := 0
	for _, item := range d.Images {
		if policy.Usage != "" && item.Usage != policy.Usage {
			return false
		}
		if item.After != "" {
			bodyUses++
		}
	}
	return bodyUses <= policy.MaxBodyUses && seoimage.ValidateBody(*d.Body, input.Scope.Paths) == nil &&
		seoimage.ValidatePlan(d.Images, *d.Body, *count, maxFeatured) == nil
}

func validEditorialReview(report db.SEOArticleReview, draft db.SEOArticleDraft, final bool) bool {
	allowedBlocking := "conditional"
	if final {
		allowedBlocking = "blocked"
	}
	if !slices.Contains([]string{"passed", allowedBlocking, "rejected"}, report.Status) ||
		!editorialList(report.Warnings, 0, 12, 280) || !editorialList(report.Unsupported, 0, 20, 320) ||
		!editorialList(report.Gaps, 0, 12, 280) || !editorialList(report.RepairInstructions, 0, 12, 360) ||
		len(report.Blocking) > 20 || len(report.Verified) > 20 || len(report.Dimensions) != len(db.SEOQADimensions()) {
		return false
	}
	for _, dimension := range db.SEOQADimensions() {
		if !slices.Contains([]string{"passed", "conditional", "rejected"}, report.Dimensions[dimension]) {
			return false
		}
	}
	for _, issue := range report.Blocking {
		if _, ok := report.Dimensions[issue.Dimension]; !ok || !editorialText(issue.Location, 160) || !editorialText(issue.Problem, 380) {
			return false
		}
	}
	for i, fact := range report.Verified {
		if slices.Contains(report.Verified[:i], fact) || !slices.Contains(draft.Citations, fact) {
			return false
		}
	}
	return report.Status != "passed" || report.Passed(draft)
}
