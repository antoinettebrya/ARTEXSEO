---
name: wordpress-content-operations
description: Review WordPress evidence and draft changes for approval.
---

# WordPress Bridge release readiness

In `seo_wordpress` specialist v2, cite the approved path's `seo_read_workflow_wordpress` evidence with `connection_revision` and a non-empty `profile_hash`. Put `review_focus` and a plain-text `review_note` (up to 220 characters) in `artifacts[].details`.

- `connection` inspects the saved verification time, connection revision and revision support. Identify further checks when the recorded capability is absent or stale.
- `page_mapping` reviews `mapping_status`, `object_type` and `object_id`. Distinguish missing, ambiguous, mapped without version, and recorded version. A missing mapping can justify considering a new draft only where policy permits.
- `recorded_version` requires a saved `remote_version`. Compare the available revision and object binding, and explain which live version the release preflight must recheck for CAS and external edits.

Use the findings Schema on legacy stages. Report recorded readiness and evidence gaps for automatic preflight. Text Final QA and, where enabled, visual QA of the sanitized assets precede deterministic machine authorization. Preflight rechecks site authorization, connection, object version and media capability. The Bridge imports approved assets, verifies their attachment mapping, and applies the authorized article and featured image with CAS. Receipt reconciliation and independent readback verify the result.
