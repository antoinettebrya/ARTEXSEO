const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");

const [staging, store, driver, lint, browser] = process.argv.slice(2);
const request = JSON.parse(fs.readFileSync(0, "utf8"));
if (request.contract_version === "WordPressThemePublicStyle@1") {
  process.stdout.write(execFileSync(process.execPath, [browser, "active-styles"], {
    input: JSON.stringify(request), maxBuffer: 64 << 10,
  }));
  process.exit(0);
}
const routes = ["/", "/artex-theme-article/"];
const hash = (value) => createHash("sha256").update(value).digest("hex");
assert.equal(request.contract_version, "WordPressThemePreview@1");
assert.equal(request.site_id, "wp-fixture");
assert.equal(request.stylesheet, "artex-managed");
assert.deepEqual(request.routes, routes);
assert.match(request.target_manifest_sha256, /^[0-9a-f]{64}$/);
const generation = path.join(store, "versions", request.target_manifest_sha256);
assert.equal(request.candidate_directory, generation);
const expected = ["index.php", "style.css"].map((name) => ({
  path: name, sha256: hash(fs.readFileSync(path.join(generation, name))),
}));
assert.deepEqual(request.changed_files, expected);
fs.cpSync(generation, path.join(staging, "preview"), { recursive: true });
execFileSync(driver, ["preview"]);
const parsed = execFileSync(lint);
const display = execFileSync(lint, ["display"]);
assert.equal(JSON.parse(display).status, "pass");
const captures = JSON.parse(execFileSync(process.execPath, [browser, "preview-frames", "共享流程已发布", "rgb(175, 195, 214)", "style.css"],
  { maxBuffer: 6 << 20, input: JSON.stringify(request.style_probes || []) }));
assert.equal(captures.length, 4);
assert.ok(captures.every((capture) => capture.template_sha256 === expected[0].sha256));
assert.ok(captures.every((capture) => capture.stylesheets.length === 1 &&
  capture.stylesheets[0].path === "style.css" && capture.stylesheets[0].sha256 === expected[1].sha256));
process.stdout.write(JSON.stringify({
  contract_version: request.contract_version, candidate_sha256: request.candidate_sha256,
  impact_manifest_sha256: request.impact_manifest_sha256,
  target_manifest_sha256: request.target_manifest_sha256, wordpress_version: "7.1.5",
  static_validation_sha256: hash(Buffer.concat([parsed, display])),
  checks: ["php_syntax", "php_display_scope", "native_template", "content", "navigation", "indexing"],
  captures,
}));
