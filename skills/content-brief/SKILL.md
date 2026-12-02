---
name: content-brief
description: Create a brief for a page and an evidence-backed search intent.
---

# Editorial content brief

In the `seo_content` specialist stage with contract v2, cite a direct `seo_read_workflow_editorial` evidence ID for the approved `path`. Anchor the brief to its `version_id` and use the captured `content_status`, title and H1 where available. Compare the query cluster and provided research to the captured page. Identify what the reader still needs and record unresolved facts in `gaps`.

In `artifacts[].details`, return `working_title` (up to 120 characters) leading with the topic and primary intent, `audience` (120) describing the reader's knowledge and immediate problem, `objective` (180) defining the outcome and required coverage, and `outline` (1–5 entries, up to 100 characters each). Lead the outline with the direct answer and main explanation, then cover comparisons, edge cases and next steps. Make the objective testable.

In a legacy findings stage use the findings Schema. In the contract v3 `write` stage use the brief as a plan for the article and return the complete draft required by that stage. Keep the draft's `brief` a plain-text summary of the audience, intent and coverage. The draft goes to independent QA.
