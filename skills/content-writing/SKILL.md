---
name: content-writing
description: Prepare an editorial proposal from a scoped brief.
---

# Evidence-backed article writing

In the contract v3 `write` stage return the complete article draft in `editorial.language` for `editorial.target_path`. Use the scoped brief and frozen sources. Follow the supplied Schema, including title, description, H1, sections and FAQ. The specialist brief stage has its own artifact Schema.

- Open the first H2 with the direct answer. Lead each H2/H3 with a concrete takeaway. Where it fits, use a 40–60 word opening paragraph for a self-contained answer. Favor active prose and specific information over generic introductions, repetition and claims without evidence.
- Ground factual claims in `editorial.sources`. Include 1–20 distinct `citations` as `{claim, evidence_id}` pairs using the source `id` verbatim. Use `expected_benefits` for projected gains and `risks` for remaining uncertainty.
- Write plain text in headings, paragraphs, FAQ, metadata and anchors. Leave out HTML, shortcodes and Markdown links. On structured updates, keep the ordered paragraph and H2/H3 slots required by the stage.
- Add a relevant `keyword_cluster` and a supported `search_intent`. Use up to eight distinct `links` with descriptive anchors to `scope.paths` other than the target. Suggest schema types only when supported by visible content.
- Fill the image fields required by the stage. The legacy `image_brief` records `purpose` and `alt`. In `SEOArticleBody@2`, use stable node IDs with identical section headings and paragraph text. Use typed emphasis, lists and scoped links where editable. Keep protected blocks and their descriptions read-only. Set `images` according to `SEOImages@1` and the frozen count, limits and placement. Independent text review and Final QA precede generation and independent visual QA. The backend authorizes the reviewed manifest for Bridge execution.

For `SEOManagedWordPressUpdate@1`, use the current stage Schema and propose only evidence-backed changes to the existing page. Bind `managed_body_update` to the frozen source hash and edit only allowed fields and existing editable slot IDs. Respect the inline markup contract. Preserve all other slots, links, list items and images. When no update is needed, keep the current title and return an empty edit list.

使用 `SEOManagedWordPressUpdate@2` 时，按冻结问题修复：给缺失 Alt 属性的已识别图片补充说明，以 `level` 修复已识别标题跳级，从段落、列表或图注中补全、替换或移除失效链接。新增站内链接只能引用 `managed_link_targets` 的路径，禁止改动引用页面。保留已有图片来源和其余属性。确实无法修复时保持原文并注明具体原因。
