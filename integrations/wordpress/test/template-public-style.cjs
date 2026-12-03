const assert = require("node:assert/strict");
const { chromium } = require("playwright");

async function readStyles(page, probes = []) {
  return Promise.all(probes.map(async ({ selector, property }) => {
    const result = { selector, property, value: "" };
    const node = page.locator(selector);
    const matches = await node.count();
    if (matches === 0) return { ...result, missing: true };
    assert.equal(matches, 1, `unambiguous style target ${selector}`);
    result.value = await node.evaluate((element, name) => {
      if (name === "attribute-class") {
        return [...element.classList].filter((token) => !/^wp-container-/.test(token)).sort().join(" ");
      }
      if (name === "attribute-style") return element.style.cssText;
      return getComputedStyle(element).getPropertyValue(name).trim();
    }, property);
    return result;
  }));
}

function fixtureBrowser(address) {
  assert.match(address || "", /^127\.0\.0\.1:\d+$/);
  return chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox", "--disable-background-networking", "--proxy-server=direct://",
      "--host-resolver-rules=MAP wp.r4.test " + address],
  });
}

async function readPublicStyles(request, address, origin, allowedRoutes, site) {
  assert.equal(request.contract_version, "WordPressThemePublicStyle@1");
  assert.equal(request.origin, origin);
  assert.equal(request.site_id, site);
  assert.ok(allowedRoutes.includes(request.route));
  assert.deepEqual(request.frames.map(({ width }) => width).sort((a, b) => a - b), [412, 1440]);
  const browser = await fixtureBrowser(address);
  try {
    for (const frame of request.frames) {
      const context = await browser.newContext({
        viewport: { width: frame.width, height: 920 }, deviceScaleFactor: 1, ignoreHTTPSErrors: true,
      });
      try {
        await context.route("**/*", (route) =>
          new URL(route.request().url()).origin === origin && ["GET", "HEAD"].includes(route.request().method())
            ? route.continue() : route.abort("blockedbyclient"));
        const page = await context.newPage();
        const stylesheetErrors = [];
        page.on("requestfailed", (request) => {
          if (request.resourceType() === "stylesheet" && new URL(request.url()).origin === origin) {
            stylesheetErrors.push(request.url());
          }
        });
        page.on("response", (response) => {
          if (response.request().resourceType() === "stylesheet" &&
              (!response.ok() || !/^text\/css(?:;|$)/i.test(response.headers()["content-type"] || ""))) {
            stylesheetErrors.push(response.url());
          }
        });
        const response = await page.goto(origin + request.route, { waitUntil: "load" });
        assert.equal(response?.status(), 200);
        assert.equal(page.url(), origin + request.route);
        assert.deepEqual(stylesheetErrors, [], "browser stylesheet responses must be readable");
        frame.computed_styles = await readStyles(page, frame.computed_styles);
      } finally {
        await context.close();
      }
    }
    return request;
  } finally {
    await browser.close();
  }
}

module.exports = { readPublicStyles, readStyles };
