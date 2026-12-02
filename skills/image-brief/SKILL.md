---
name: image-brief
description: Prepare image requirements and accessibility guidance.
---

# Accessible image requirements

In `seo_image` specialist v2, cite the direct `seo_read_workflow_editorial` row for the approved `path` and bind the artifact to its `version_id`. Use `image_count` and `image_capture_status` when present to identify a visual gap. A partial capture leaves existing imagery uncertain.

Fill `artifacts[].details` with these requirements.

- `purpose` (up to 180 characters) identifies what the illustration, diagram or workflow should make clear. Specify the entities or relationships the image must convey.
- `placement` (100) identifies the section and position. Choose `aspect_ratio` from `1:1`, `4:3`, `3:2`, `16:9`, `9:16` or `flexible` so the template can reserve suitable space.
- `usage` is `informative` or `decorative`. For informative images, `alt_text` is non-empty and at most 125 characters. Describe the relevant visual information for screen readers, without markup or keyword stuffing. Decorative images use `alt_text: ""`.
- `rights_requirements` (160) specifies original creation or the license and attribution requirements to verify.

Use the findings Schema on legacy stages. For an editorial stage using `SEOImages@1`, propose exactly the frozen `editorial.image_count` in `images`. Give each asset a stable ID, purpose, aspect ratio, usage, Alt, placement after a body node, featured choice, and required or optional status. One approved asset may serve both placements. The legacy editorial `image_brief` uses only `purpose` and `alt`. The Runtime generates assets after text Final QA and routes the sanitized bytes through independent visual QA.
