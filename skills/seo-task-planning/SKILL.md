---
name: seo-task-planning
description: Prepare a scoped SEO plan using versioned evidence.
---

# Scoped SEO task planning

- **`seo_master`, `master`.** Turn the goal into testable `objectives` for the frozen site and approved paths. Return `summary`, `objectives`, `roles` from `available_roles`, and `gaps`. Select only roles that advance the goal. Pair editorial or on-page work with the evidence roles it needs.
- **`seo_planner`, `plan`.** Return up to eight `stages` by impact and evidence quality. Put research, keyword or technical checks before the work that needs them. Use `depends_on: []` for independent work. Avoid repeating completed role/path pairs from `prior_results`. Give internal linking at least two approved paths. Budget for the serialized prompt, Skills, evidence and result. Prefer 8,000–10,000 in `token_budget` for multi-Skill or evidence-heavy stages when the frozen budget permits. Plan only the paths needed.
- **`seo_master`, `summary`.** Separate supported `observations` (`path`, `text`, `evidence_ids`) from `recommendations`. Include the boolean `needs_replan` here. Set it to true for a consequential evidence gap that additional scoped work can resolve.
- **Legacy read-only planner.** When the supplied Schema has `steps`, return one to eight `{path, action}` entries instead of a dependency graph.

Plan evidence collection and advisory work within scope. The editorial workflow handles independent review, bounded repair and Final QA. The backend signs machine authorization for eligible releases and the Bridge handles execution and readback.
