const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const { execFileSync } = require("node:child_process");
const { readFileSync } = require("node:fs");
const { chromium } = require("playwright");
const { readPublicStyles, readStyles } = require("./template-public-style.cjs");

const origin = "https://wp.r4.test";
const route = "/native-elementor/";
const originalHeading = "Original Heading";
const candidateHeading = "隔离运行器已审核标题";
const mode = process.argv[2];
const object = process.env.ARTEX_WP_ELEMENTOR_OBJECT;
const fixtureAddress = process.env.ARTEX_WP_FIXTURE_ADDR;

async function main() {
  assert.ok(["baseline", "preview", "restored"].includes(mode));
  assert.match(object, /^[1-9][0-9]*$/);
  assert.match(fixtureAddress, /^127\.0\.0\.1:\d+$/);
  const request = mode === "preview" ? JSON.parse(readFileSync(0, "utf8")) : null;
  if (request?.contract_version === "WordPressThemePublicStyle@1") {
    process.stdout.write(JSON.stringify(await readPublicStyles(request, fixtureAddress, origin, [route], "wp-fixture")));
    return;
  }
  if (request) {
    assert.equal(request.contract_version, "WordPressThemePreview@1");
    assert.deepEqual(request.routes, [route]);
    const edits = JSON.parse(request.native_patch);
    assert.equal(edits.source_hash, request.native_elementor.source_hash);
    assert.deepEqual(edits.changes, [{node_id: "caab002", field: "title", value: candidateHeading}]);
  }
  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox", "--disable-background-networking", "--proxy-server=direct://",
      "--host-resolver-rules=MAP wp.r4.test " + fixtureAddress],
  });
  try {
    const context = await browser.newContext({ignoreHTTPSErrors: true, deviceScaleFactor: 1, viewport: {width: 1440, height: 900}});
    await context.route("**/*", (request) => new URL(request.request().url()).origin === origin ?
      request.continue() : request.abort("blockedbyclient"));
    const page = await context.newPage();
    async function publicPage(heading, width) {
      await page.setViewportSize({width, height:900});
      const res = await page.goto(origin + route, {waitUntil: "networkidle"});
      assert.equal(res.status(), 200);
      await page.locator('[data-id="caab002"]').getByText(heading, {exact: true}).waitFor({timeout: 15000});
      assert.equal(await page.locator('[data-id="caab004"]').getByRole("link", {name: "Original Button"}).getAttribute("href"), "/");
      await page.getByText("Protected widget output", {exact: true}).waitFor();
      const robots = await page.locator('head meta[name="robots"]').first().getAttribute("content", {timeout: 1000}).catch(() => "");
      assert.doesNotMatch(robots || "", /(?:^|[\s,])noindex(?:$|[\s,])/i);
      return res;
    }

    let native;
    let staticProof;
    const heading = request ? candidateHeading : originalHeading;
    if (request) {
      await publicPage(originalHeading, 1440);
      const proof = execFileSync(process.env.ARTEX_WP_ELEMENTOR_CLI, ["eval-file", "/var/www/html/wp-content/elementor-fixture.php",
        "runtime-render", object, Buffer.from(request.native_patch).toString("base64")], {encoding: "utf8"});
      native = JSON.parse(proof.split("\n").find((line) => line.startsWith('{"target_hash":')));
      assert.match(native.target_hash, /^[a-f0-9]{64}$/);
      staticProof = createHash("sha256").update(proof.trim()).digest("hex");
    }
    const captures = [];
    for (const width of [1440, 412]) {
      const response = await publicPage(heading, width);
      if (request) {
        const screenshot = await page.screenshot({animations: "disabled", type: "png"});
        assert.ok(screenshot.length > 5000);
        captures.push({route, width, template_sha256: native.target_hash,
          screenshot: screenshot.toString("base64"), public_html: await response.text(),
          computed_styles: await readStyles(page, request.style_probes)});
      }
    }
    await page.setViewportSize({width: 1440, height: 900});
    await page.goto(origin + "/wp-login.php");
    await page.locator("#user_login").fill("fixture-admin");
    await page.locator("#user_pass").fill("fixture-only-admin");
    await Promise.all([page.waitForURL((url) => url.pathname.startsWith("/wp-admin/")), page.locator("#wp-submit").click()]);
    const editor = await page.goto(origin + "/wp-admin/post.php?post=" + object + "&action=elementor", {waitUntil: "domcontentloaded"});
    assert.equal(editor.status(), 200);
    await page.waitForFunction((id) => {
      const doc = window.elementor?.documents?.getCurrent?.();
      return doc?.container && String(doc.id || doc.config?.id) === id;
    }, object, {timeout: 45000});
    await page.frameLocator("#elementor-preview-iframe").locator('[data-id="caab002"]').getByText(heading, {exact: true}).waitFor({timeout: 20000});
    if (!request) return;
    process.stdout.write(JSON.stringify({contract_version: request.contract_version, candidate_sha256: request.candidate_sha256,
      impact_manifest_sha256: request.impact_manifest_sha256,
      target_manifest_sha256: request.target_manifest_sha256, wordpress_version: native.core, static_validation_sha256: staticProof,
      checks: ["native_template", "content", "navigation", "indexing", "elementor_native_schema", "editor_reopen"], captures,
      native_target_sha256: native.target_hash}));
  } finally {
    await browser.close();
  }
}

main().catch((error) => { console.error(error); process.exitCode = 1; });
