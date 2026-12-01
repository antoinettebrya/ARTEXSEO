import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";
import ts from "typescript";

const groups = [
  [
    ["dashboard", "/dashboard"],
    ["chat", "/chat"],
    ["tasks", "/function/tasks"],
    ["findings", "/function/findings"],
    ["traffic", "/function/traffic"],
    ["commands", "/function/commands"],
    ["llm-records", "/function/llm-records"],
    ["assets", "/function/assets"],
    ["sync", "/function/sync"],
    ["workspace", "/function/workspace"],
  ],
  [
    ["llm", "/system/llm"],
    ["agents", "/system/agents"],
    ["mcp", "/system/mcp"],
    ["skills", "/system/skills"],
    ["tools", "/system/tools"],
    ["notify", "/system/notify"],
    ["chat-bridge", "/system/chat-bridge"],
    ["intercept", "/system/intercept"],
    ["asset-intercept", "/system/intercept/assets"],
    ["approvals", "/system/intercept/approvals"],
    ["logs", "/system/logs"],
    ["settings", "/system/settings"],
  ],
];

test("the 22 SEO navigation slots retain their original IDs, group order and direct routes", () => {
  const url = new URL("../src/navigation/sidebar/sidebar-items.ts", import.meta.url);
  const source = ts.transpileModule(readFileSync(url, "utf8"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS },
  }).outputText;
  const exports = {};
  vm.runInNewContext(source, {
    exports,
    require(name) {
      if (name === "@/i18n") return { t: (text) => text };
      if (name === "lucide-react") return {};
      throw new Error("Unexpected dependency " + name);
    },
  });
  assert.deepEqual(
    Array.from(exports.sidebarItems, (group) => group.id),
    [1, 2],
  );
  assert.deepEqual(
    Array.from(exports.sidebarItems, (group) => Array.from(group.items, (item) => [item.id, item.url])),
    groups,
  );
  for (const [, path] of groups.flat()) {
    assert.ok(
      existsSync(new URL("../src/app/(main)" + path + "/page.tsx", import.meta.url)),
      `missing direct page for ${path}`,
    );
  }
});
