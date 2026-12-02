---
name: keyword-research
description: Evaluate search query candidates from attributed sources.
---

# Evidence-bound keyword research

Group observed queries by intent and market. Review positions 4–15 with meaningful impressions for direct-answer or subtopic gaps. Check positions 1–5 for weak CTR against comparable queries before suggesting title or description edits. Verify coverage gaps against the captured page when available. Treat the ranges as heuristics.

- **`seo_keyword_research`, specialist v2.** In `artifacts[].details`, copy `query` (120 characters) from the cited `seo_read_workflow_gsc` query or `seo_read_workflow_market` keyword for the path. Set `intent` from the stage enum and `assessment` (180) to the relevance and proposed action. The server attaches observed metrics.
- **`seo_researcher`, specialist v2.** Apply these heuristics to GSC evidence. Put only `focus`, `finding` and `next_check` in artifact details, with evidence matching the focus.

Use the legacy findings Schema when applicable. Put missing evidence in `gaps`. Report only measured metrics.
