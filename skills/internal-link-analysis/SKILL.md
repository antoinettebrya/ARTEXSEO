---
name: internal-link-analysis
description: Propose traceable links between approved pages.
---

# Evidence-backed internal linking

For `seo_internal_link` specialist v2, cite direct `seo_read_workflow_links` evidence covering both the artifact `path` and `details.target_path`. Each page needs a captured `version_id`. Choose two distinct approved paths and check that the destination is absent from the source's `outgoing_paths`. Missing or incomplete link evidence belongs in `gaps`.

In `artifacts[].details`, return `target_path`, `anchor` (up to 100 characters), `placement` (120), and `reason` (160). Use a natural, topic-specific anchor, usually 3–7 words, that describes the destination. Identify the exact section and the reader's reason to follow the link. Keep all three descriptions plain text and omit generic anchors such as “click here.”

Use the findings Schema in legacy stages. Treat links as proposals for editorial use and independent QA. The authorized Bridge executes only the changes admitted by the site policy and release contract.
