const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const fs = require("node:fs");
const { chromium } = require("playwright");

async function main() {
  const [mode, label, expectBackground, ...expectedSheets] = process.argv.slice(2);
  const address = process.env.ARTEX_WP_FIXTURE_ADDR;
  const origin = "https://wp.r4.test";
  assert.match(address || "", /^127\.0\.0\.1:\d+$/);
  assert.ok(["preview", "preview-frames", "active", "active-styles"].includes(mode));
  const captureFrames = mode === "preview-frames";
  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox", "--disable-background-networking", "--proxy-server=direct://",
      "--host-resolver-rules=MAP wp.r4.test " + address],
  });
  try {
    if (mode === "active-styles") {
      const request = JSON.parse(fs.readFileSync(0, "utf8"));
      assert.equal(request.contract_version, "WordPressThemePublicStyle@1");
      assert.equal(request.site_id, "wp-fixture");
      assert.equal(request.origin, origin);
      assert.ok(["/", "/artex-theme-article/"].includes(request.route));
      assert.equal(request.frames.length, 2);
      for (const frame of request.frames) {
        assert.ok([1440, 412].includes(frame.width));
        const context = await browser.newContext({
          viewport: { width: frame.width, height: 920 }, deviceScaleFactor: 1, ignoreHTTPSErrors: true,
        });
        try {
          await context.route("**/*", (request) => new URL(request.request().url()).origin === origin ?
            request.continue() : request.abort("blockedbyclient"));
          const page = await context.newPage();
          const response = await page.goto(origin + request.route, { waitUntil: "load" });
          assert.equal(response?.status(), 200);
          assert.equal(page.url(), origin + request.route);
          for (const style of frame.computed_styles) {
            const node = page.locator(style.selector);
            assert.equal(await node.count(), 1);
            style.value = await node.evaluate((element, property) => getComputedStyle(element).getPropertyValue(property).trim(), style.property);
          }
        } finally {
          await context.close();
        }
      }
      process.stdout.write(JSON.stringify(request));
      return;
    }
    const evidence = [];
    for (const route of ["/", "/artex-theme-article/"]) {
      const result = { route };
      for (const width of [1440, 412]) {
        const context = await browser.newContext({
          viewport: { width, height: 920 }, deviceScaleFactor: 1, ignoreHTTPSErrors: true,
          extraHTTPHeaders: mode !== "active" ? { "X-Artex-Fixture-Theme-Preview": "isolated-preview" } : {},
        });
        try {
          await context.route("**/*", (request) => new URL(request.request().url()).origin === origin ?
            request.continue() : request.abort("blockedbyclient"));
          const page = await context.newPage();
          const response = await page.goto(origin + route, { waitUntil: "load" });
          const source = response.headers()["x-artex-fixture-template-sha256"];
          assert.equal(response?.status(), 200, `${mode} at ${route} (${width}px, template ${source || "unknown"})`);
          assert.match(source || "", /^[0-9a-f]{64}$/);
          assert.equal(result.actual_template_sha256 || source, source);
          result.actual_template_sha256 = source;
          assert.equal(await page.locator("h1").textContent(), label, `${mode} rendering at ${route} (${width}px, ${source})`);
          if (route !== "/") {
            await page.getByRole("heading", { name: "原站专题文章", exact: true }).waitFor();
          }
          const link = page.getByRole("link", { name: "查看本站专题" });
          assert.equal(new URL(await link.getAttribute("href"), origin).href, origin + "/artex-theme-article/");
          const image = page.getByAltText("站点本地示意图");
          assert.ok(await image.evaluate((el) => el.complete && el.naturalWidth > 0));
          assert.equal(await page.locator("main").evaluate((el) => getComputedStyle(el).flexDirection), width > 600 ? "row" : "column");
          if (expectBackground) {
            assert.equal(await page.locator("body").evaluate((el) => getComputedStyle(el).backgroundColor), expectBackground,
              `public computed stylesheet background at ${route} / ${width}px`);
          }
          assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
          const screenshot = await page.screenshot({ fullPage: true, animations: "disabled" });
          if (captureFrames) {
            const publicBody = await page.locator("main").evaluate((element) => {
              const text = [];
              const nodes = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
              while (nodes.nextNode()) text.push(nodes.currentNode.textContent);
              return text.join(" ").trim().split(/\s+/u).join(" ");
            });
            assert.ok(publicBody);
            assert.equal(await page.locator('meta[name="robots"][content*="noindex"]').count(), 0);
            const stylesheets = [];
            for (const path of expectedSheets) {
              const link = await page.locator('link[rel="stylesheet"]').evaluateAll((nodes, path) =>
                nodes.map((n) => n.href).find((href) => new URL(href).pathname.endsWith("/" + path)), path);
              assert.ok(link, `candidate stylesheet ${path} is present in the browser document`);
              const bytes = await page.evaluate(async (url) => {
                const response = await fetch(url, { cache: "no-store", credentials: "omit" });
                if (!response.ok) throw new Error(`stylesheet HTTP ${response.status}`);
                return Array.from(new Uint8Array(await response.arrayBuffer()));
              }, link);
              stylesheets.push({ path, sha256: createHash("sha256").update(Buffer.from(bytes)).digest("hex") });
            }
            const publicHTML = (await response.body()).toString("utf8").replaceAll(
              "/wp-content/themes/artex-preview/", "/wp-content/themes/artex-managed/");
            evidence.push({ route, width, template_sha256: source, screenshot: screenshot.toString("base64"),
              public_body_sha256: createHash("sha256").update(publicBody).digest("hex"),
              public_html: publicHTML, stylesheets, ...(expectBackground ? {computed_styles: [{
                selector: "body", property: "background-color",
                value: await page.locator("body").evaluate((el) => getComputedStyle(el).backgroundColor),
              }]} : {}) });
          }
          result[width === 1440 ? "desktop_render_sha256" : "mobile_render_sha256"] =
            createHash("sha256").update(screenshot).digest("hex");
        } finally {
          await context.close();
        }
      }
      if (!captureFrames) evidence.push(result);
    }
    process.stdout.write(JSON.stringify(evidence));
  } finally {
    await browser.close();
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
