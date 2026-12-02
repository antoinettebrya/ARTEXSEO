---
name: content-refresh
description: Propose updates to an existing content version.
---

# Content refresh and QA repair

- **`seo_on_page`, specialist v2.** Cite a versioned editorial evidence row for the path. In `artifacts[].details`, choose its `field` (`title`, `description` or `h1`), write a distinct plain-text `suggestion` (200 characters, without angle brackets) and give the `reason` (160). Lead with query intent. Treat CTR gains as hypotheses.
- **`seo_content`, `write` in update mode.** Inspect `editorial.original` and its frozen version. Fill `page_issues`, `preserved` and `repair_targets` with defects, verified material to retain and edits. Note `intent_gaps`. Keep the required WordPress slot order and kinds.
- **`seo_repairer`, `repair`.** Work from `editorial.prior.draft` and the supplied `issues`, `unsupported_claims`, `source_gaps` and `repair_instructions`. Resolve each blocker. Retain supported material and remove or correct unsupported claims. Return a complete draft with citations from `editorial.sources` for independent QA.

Follow the stage Schema, including legacy findings. Eligible changes go through Final QA, machine authorization and the Bridge.
