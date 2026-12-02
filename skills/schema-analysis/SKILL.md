---
name: schema-analysis
description: Review structured-data observations against visible content.
---

# Structured data diagnosis

For `seo_technical` specialist v2, use `artifacts[].details.check = "structured_data"`. Cite a page-version row with `jsonld_count`.

- `jsonld_invalid > 0` warrants `warning` or `critical` by impact. Check syntax and required fields before identifying the cause.
- `jsonld_count == 0` is `info` or `warning`. Consider types supported by the page, such as `Article` or `BreadcrumbList`.
- A positive count with zero invalid entries establishes baseline coverage. Check entity completeness separately from rich-result eligibility. Report absent counts as gaps.

Match proposed markup to visible content. Omit unverified ratings, prices and FAQs. Keep changes advisory for independent QA and follow the stage Schema.
