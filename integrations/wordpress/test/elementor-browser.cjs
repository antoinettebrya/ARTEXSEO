const assert = require("node:assert/strict");
const { chromium } = require("playwright");

async function main() {
  const [id, phase] = process.argv.slice(2);
  const address = process.env.ARTEX_WP_FIXTURE_ADDR;
  assert.match(address || "", /^127\.0\.0\.1:\d+$/);
  assert.match(id, /^[1-9][0-9]*$/);
  assert(["original", "updated", "restored"].includes(phase));
  const updated = phase === "updated";
  const word = updated ? "Updated" : "Original";
  const origin = "https://wp.r4.test";
  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox", "--disable-background-networking",
      "--proxy-server=direct://", "--host-resolver-rules=MAP wp.r4.test " + address],
  });
  try {
    const desktop = { width: 1440, height: 900 };
    const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport: desktop });
    await context.route("**/*", (route) => new URL(route.request().url()).origin === origin ?
      route.continue() : route.abort("blockedbyclient"));
    const page = await context.newPage();
    const heading = updated ? "Updated Native Heading" : "Original Heading";
    const button = updated ? "Updated Native Button" : "Original Button";
    const beforeUrl = updated ? "/link-target/" : "/";
    async function verifyRendered(layout) {
      const headline = layout.locator('[data-id="caab002"]').getByText(heading, { exact: true });
      await headline.waitFor({ timeout: 30000 });
      await layout.locator('[data-id="caab003"]').getByText(updated ? "native meaning" : "meaning", { exact: true }).waitFor();
      assert.equal(await layout.locator('[data-id="caab004"]').getByRole("link", { name: button }).getAttribute("href"), beforeUrl);
      assert.match(await layout.locator('[data-id="caab005"] img').getAttribute("alt"), new RegExp(word + " visual evidence"));
      await layout.locator('[data-id="caab005"]').getByText(updated ? "Updated native caption" : "Original caption", { exact: true }).waitFor();
      await layout.getByText("Protected widget output", { exact: true }).waitFor();
      const direction = await layout.locator('[data-id="caab001"]').evaluate(
        (element) => getComputedStyle(element).getPropertyValue("--flex-direction").trim());
      assert.equal(direction, updated ? "row" : "column");
    }
    const response = await page.goto(origin + "/native-elementor/", { waitUntil: "domcontentloaded" });
    assert.equal(response.status(), 200);
    await verifyRendered(page);
    await page.setViewportSize({ width: 412, height: 900 });
    await verifyRendered(page);
    if (phase === "original") {
      console.log("Elementor public baseline and CSS verified");
      return;
    }
    await page.setViewportSize(desktop);
    await page.goto(origin + "/wp-login.php");
    await page.locator("#user_login").fill("fixture-admin");
    await page.locator("#user_pass").fill("fixture-only-admin");
    await Promise.all([
      page.waitForURL((url) => url.pathname.startsWith("/wp-admin/")),
      page.locator("#wp-submit").click(),
    ]);
    const editor = await page.goto(origin + "/wp-admin/post.php?post=" + id + "&action=elementor", { waitUntil: "domcontentloaded" });
    assert.equal(editor.status(), 200);
    await page.waitForFunction((documentId) => {
      const current = window.elementor?.documents?.getCurrent?.();
      return current?.container && String(current.id || current.config?.id) === documentId;
    }, id, { timeout: 45000 });
    await verifyRendered(page.frameLocator("#elementor-preview-iframe"));
    console.log("Elementor " + phase + " public rendering, native editor reopen and preview verified");
  } finally {
    await browser.close();
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
