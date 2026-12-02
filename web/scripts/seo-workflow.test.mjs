import assert from "node:assert/strict";
import test from "node:test";

import { stageColumns } from "../src/features/seo/workflow-graph.ts";

test("shows independent specialists in one column and their joint dependency in the next", () => {
  const stages = [
    { key: "master", depends_on: [] },
    { key: "plan-1", depends_on: ["master"] },
    { key: "research", depends_on: ["plan-1"] },
    { key: "keyword", depends_on: ["plan-1"] },
    { key: "technical", depends_on: ["research", "keyword"] },
    { key: "summary-1", depends_on: ["technical"] },
  ];
  assert.deepEqual(stageColumns(stages).map((column) => column.map((stage) => stage.key)), [
    ["master"], ["plan-1"], ["research", "keyword"], ["technical"], ["summary-1"],
  ]);
});

test("retains completed stage references when a new plan supersedes their original planner", () => {
  const stages = [
    { key: "master", depends_on: [] },
    { key: "g1-complete", depends_on: ["plan-1"] },
    { key: "plan-2", depends_on: ["master", "g1-complete"] },
    { key: "g2-specialist", depends_on: ["plan-2"] },
  ];
  assert.deepEqual(stageColumns(stages).map((column) => column.map((stage) => stage.key)), [
    ["master", "g1-complete"], ["plan-2"], ["g2-specialist"],
  ]);
});
