---
name: seo-quality-assurance
description: Review SEO evidence and proposals independently.
---

# Independent SEO review and Final QA

Review the full `editorial.prior.draft` against `editorial.sources`, the scoped site and version, and `editorial.original` for updates. Final QA independently repeats the review on the current revision. Use earlier findings as checks to reproduce.

Rate each `dimension_results` key `passed`, `conditional` or `rejected`.

1. `search_intent` – check that H1, opening answer and structure serve the query.
2. `factual_accuracy` – confirm each verifiable claim against a supplied source.
3. `source_coverage` – confirm relevant evidence is used. Include each verified `{claim, evidence_id}` citation in `verified_facts`.
4. `content_quality` – check information density, direct answers and filler.
5. `originality` – check for original synthesis and meaningful improvements on updates.
6. `structure` – check logical H2/H3 hierarchy, scannable paragraphs and applicable slot preservation.
7. `keyword_coverage` – check natural use of the primary and related terms.
8. `cannibalization` – check the page angle against evidence for adjacent scoped pages.
9. `internal_links` – check approved distinct paths and descriptive anchors.
10. `language_quality` – check fluency and the frozen `editorial.language`.
11. `duplication` – flag repeated paragraphs or FAQ entries.
12. `compliance` – check plain text and distinguish measured facts from expected benefits.
13. `technical_consistency` – check title (140 characters), description (260), H1 (160), alt (125) and alignment between visible content and schema suggestions.

- `seo_qa` / `review` uses `overall_status: "conditional"` for fixable failures, with precise `blocking_issues` (`dimension`, `location`, `problem`) and actionable `repair_instructions`. Use `rejected` for an unfit proposal. The Runtime manages bounded automatic repair and review.
- `seo_final_qa` / `final_qa` uses `blocked` or `rejected` when the draft cannot pass. Keep the same dimension values and independently verify the cited source, original and final changes.

Set `overall_status: "passed"` only when all 13 dimensions pass, `verified_facts` matches every citation, and `blocking_issues`, `unsupported_claims` and `source_gaps` are empty. The backend evaluates machine authorization; the Bridge executes and verifies eligible releases.

For `SEOArticleBody@2`, review stable slots, allowed links, preserved lists, Alt and captions, and the planned image uses against the frozen version. Text Final QA covers the plan. The subsequent visual QA independently checks the actual sanitized asset for intended subject, readable text, accessibility and fitness next to the reviewed copy.

For `SEOManagedWordPressUpdate@1`, review the frozen page and proposed slot edits together. Check that each change addresses the archived evidence and stays within the authorized fields. Verify the retained links, list items, image references, Alt and caption context. Accept an empty edit list when the source shows that the page needs no change.

使用 `SEOManagedWordPressUpdate@2` 时，逐项对照冻结问题与拟修改槽位，确认对应图片 Alt、标题级别或无效链接确实得到处理，并核对引用路径、图片来源和原有字节保留情况。标明尚未修复的问题，空编辑不代表解决。
