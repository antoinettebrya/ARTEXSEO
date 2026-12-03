const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const { chromium } = require("playwright");

async function main() {
  const mode = process.argv[2];
  const styledText = process.argv[4];
  const routes = JSON.parse(process.argv[3] || '["/"]');
  const address = process.env.ARTEX_WP_FIXTURE_ADDR;
  const origin = "https://wp.r4.test";
  assert.ok(["preview", "active", "restore-preview", "restored", "styled"].includes(mode));
  assert.ok(routes.length > 0 && routes.every((path) => ["/", "/filtered-route/"].includes(path)));
  assert.match(address || "", /^127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox", "--disable-background-networking", "--proxy-server=direct://", "--host-resolver-rules=MAP wp.r4.test " + address],
  });
  try {
    const proofs = [];
    for (const path of routes) {
      for (const width of [1440, 412]) {
        const context = await browser.newContext({
          viewport: { width, height: 920 }, ignoreHTTPSErrors: true,
          extraHTTPHeaders: mode.includes("preview") ? { "X-Artex-Fixture-Block-Preview": "isolated-block-preview" } : {},
        });
        try {
          await context.route("**/*", (request) => new URL(request.request().url()).origin === origin ?
            request.continue() : request.abort("blockedbyclient"));
          const page = await context.newPage();
          const response = await page.goto(origin + path, { waitUntil: "load" });
          assert.equal(response?.status(), 200, `${mode} HTTP at ${path} ${width}px`);
          if (mode.includes("preview")) {
            assert.match(response.headers()["x-artex-fixture-block-source"] || "", /^artex-block-preview\/\//,
              `native staged theme missing at ${path} ${width}px`);
          }
          if (mode === "styled") {
            const styles = await page.getByText(styledText, {exact: true}).evaluate((element) => {
              const css = getComputedStyle(element);
              return [css.color, css.paddingTop, css.fontSize];
            });
            assert.deepEqual(styles, ["rgb(18, 52, 86)", "12px", "22px"]);
          } else {
            const heading = page.getByRole("heading", { name: "结构更新验收", exact: true });
            assert.equal(await heading.count(), mode.startsWith("restore") ? 0 : 1, `${mode} changed heading at ${path} ${width}px`);
          }
          const navLink = page.getByRole("link", { name: "首页", exact: true });
          const openMenu = page.locator(".wp-block-navigation__responsive-container-open");
          const collapsed = !(await navLink.isVisible()) && await openMenu.isVisible();
          if (collapsed) await openMenu.click();
          await navLink.waitFor({ state: "visible", timeout: 5000 });
          if (collapsed) await page.locator(".wp-block-navigation__responsive-container-close").click();
          assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
          const image = await page.screenshot({ fullPage: true, animations: "disabled" });
          proofs.push({ path, width, sha256: createHash("sha256").update(image).digest("hex") });
        } finally {
          await context.close();
        }
      }
    }
    process.stdout.write(JSON.stringify(proofs));
  } finally {
    await browser.close();
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
