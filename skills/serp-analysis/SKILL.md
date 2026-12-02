---
name: serp-analysis
description: Compare search results using saved snapshots.
---

# Archived SERP and visibility analysis

For `seo_researcher` specialist v2, put `focus`, `finding` (200 characters) and `next_check` (160) in `artifacts[].details`. Cite direct versioned evidence for the artifact `path`.

- `serp` uses `seo_read_workflow_serp`. Compare positions and `result_types` by query, language, device and date. Use features such as snippets, related questions or video to suggest a format to test (definitions, steps or Q&A).
- `visibility` uses `seo_read_workflow_gsc`. Assess clicks, impressions, CTR and position in the recorded window. Require a comparison window for trends.
- `page` uses `seo_read_page_versions`. Check status, title and canonical before recommending expansion.

Keep `finding` observational and `next_check` specific. Record missing evidence in `gaps`. Use the legacy findings Schema when supplied.
