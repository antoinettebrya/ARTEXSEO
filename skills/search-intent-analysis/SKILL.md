---
name: search-intent-analysis
description: Classify query intent against the site's stated objective.
---

# Search intent classification

Classify the observed query using dated Search Console or market evidence and any captured result features supplied in the stage. Compare its likely task with the target page's captured title and any available H1 or purpose. Investigate high impressions with weak CTR as a possible mismatch alongside ranking and result layout.

- `informational` covers definitions, how-to and troubleshooting. Give the answer first and organize supporting detail under clear headings.
- `commercial` covers comparison, reviews and alternatives. Explain selection criteria and trade-offs.
- `transactional` covers purchases, pricing, downloads and signups. Make the next step and user value clear.
- `navigational` covers brand, product or portal queries. Match the exact entity to its relevant path.
- `mixed` covers evidence of multiple intents. Serve the immediate task first and the secondary task where useful.
- `unknown` covers insufficient evidence. Explain the ambiguity in `gaps`.

For `seo_keyword_research` specialist v2, the classification goes in `artifacts[].details.intent` with the captured `query` and `assessment`. Other stages use their own Schema. Keep taxonomy guidance separate from their output fields.
