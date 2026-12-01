const assert = require("node:assert/strict");
const { chromium } = require("playwright");

async function main() {
  const viewport = { width: Number(process.argv[2]), height: 900 };
  const base = process.env.ARTEX_WP_UI_BASE;
  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox"],
  });
  try {
    const context = await browser.newContext({ viewport, ignoreHTTPSErrors: true, locale: "en-US" });
    await context.addCookies([{
      name: "__Host-artex_seo_account",
      value: process.env.ARTEX_WP_UI_SESSION,
      url: base,
      secure: true,
      httpOnly: true,
      sameSite: "Strict",
    }]);
    await context.addInitScript(() => {
      localStorage.setItem("artex_token", "seo-site-member");
      localStorage.setItem("artex.locale", "en");
    });
    const page = await context.newPage();
    page.setDefaultTimeout(12000);
    await page.goto(base + "/function/workspace/?site=wp-fixture");
    const panel = page.getByText("WordPress approvals", { exact: true });
    await panel.waitFor();
    const proposal = process.env.ARTEX_WP_UI_PROPOSAL;
    const row = page.getByRole("row").filter({ hasText: proposal });
    await row.getByRole("button").click();
    await page.getByText("Review proposed changes", { exact: true }).waitFor();
    await page.getByRole("button", { name: "Run preflight" }).click();
    const execute = page.getByRole("button", { name: "Execute approved changes" });
    await execute.waitFor();
    assert(await execute.isDisabled());
    await page.getByText("Confirm this WordPress execution").click();
    const reply = page.waitForResponse((res) => res.request().method() === "POST" && res.url().endsWith("/execute"));
    await execute.click();
    const executed = await reply;
    assert.equal(executed.status(), 202);
    const job = await executed.json();
    assert.equal(job.status, "verified");
    await Promise.all([
      page.waitForURL((url) => url.pathname.includes("/function/commands") && url.searchParams.get("execution") === job.execution_id),
      page.getByRole("link", { name: /Execution receipt/ }).click(),
    ]);
    await page.getByText("independent_readback_verified", { exact: false }).first().waitFor().catch(async (error) => {
      throw new Error(`Receipt panel at ${page.url()}: ${(await page.locator("main").innerText().catch(() => "")).slice(0, 1400)}`, { cause: error });
    });
    await page.reload();
    await page.getByText("independent_readback_verified", { exact: false }).first().waitFor();
    // The same approved revision now conflicts with the real remote object.
    await page.goto(base + "/function/workspace/?site=wp-fixture");
    await page.getByRole("row").filter({ hasText: proposal }).getByRole("button").click();
    const stale = page.waitForResponse((res) => res.request().method() === "POST" && res.url().endsWith("/preflight"));
    await page.getByRole("button", { name: "Run preflight" }).click();
    assert.equal((await stale).status(), 409);
    await page.getByRole("alert").filter({ hasText: /version|scope|conflict/i }).first().waitFor();
    await page.goto(base + "/function/assets/?site=wp-fixture");
    await page.getByText("WordPress Bridge", { exact: true }).waitFor();
    const health = page.waitForResponse((res) => res.request().method() === "POST" && res.url().endsWith("/health"));
    await page.getByRole("button", { name: "Check connection" }).click();
    assert.equal((await health).status(), 200);
    await page.getByText("Verified", { exact: true }).first().waitFor();
    assert.equal(await page.getByLabel("Application Password").count(), 0);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    console.log(`WRT-26: ${viewport.width}px preflight, confirmation, write, refreshed receipt, conflict alert, and site-scoped connection view`);
  } finally {
    await browser.close();
  }
}
main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
