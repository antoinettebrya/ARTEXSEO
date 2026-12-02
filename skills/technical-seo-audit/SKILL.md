---
name: technical-seo-audit
description: Review search-facing technical signals for approved pages.
---

# Technical SEO audit

For `seo_technical` specialist v2, put `check`, `severity` (`info`, `warning` or `critical`), `finding` (200 characters) and `next_check` (160) in `artifacts[].details`. Cite `seo_read_page_versions` with its `version_id`.

- `http_status` distinguishes success, redirect, 4xx and 5xx. Prioritize errors blocking indexable pages. An MCP `seo_read_mcp_summary` `status_code` also qualifies.
- `canonical` checks `self`, `different` or `absent` in `canonical_state`. Verify unintended targets.
- `robots` checks `robots` and `robots_header`. Flag unintended `noindex` and verify actual index status separately.
- `structured_data` checks `jsonld_count` and `jsonld_invalid` against visible content.

For `seo_on_page`, check clarity and uniqueness of captured title, description or H1 from `seo_read_workflow_editorial`. Follow its stage Schema. Use findings on legacy stages and report missing evidence in `gaps`.
