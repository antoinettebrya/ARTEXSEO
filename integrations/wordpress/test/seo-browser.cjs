const assert = require("node:assert/strict");
const { chromium } = require("playwright");
const chinese = require("../../../web/src/i18n/locales/zh-CN.json");

const width = Number(process.argv[2]);
const base = process.env.ARTEX_R505_UI_BASE;
const site = process.env.ARTEX_R505_UI_SITE;
const initial = process.env.ARTEX_R505_UI_INITIAL;
const followup = process.env.ARTEX_R505_UI_FOLLOWUP;
const operation = process.env.ARTEX_R505_UI_OPERATION;
const awaitingRecovery = process.env.ARTEX_R505_UI_EXPECT === "delivery_unknown";
const api = "/api/seo/v1/sites/" + site;
const language = width === 412 ? "zh-CN" : "en";
const tr = (value) => language === "zh-CN" ? chinese[value] ?? value : value;

async function newContext(browser, token, memberSession = "") {
  const context = await browser.newContext({
    viewport: { width, height: 900 }, ignoreHTTPSErrors: true, locale: language, serviceWorkers: "block",
  });
  await context.route("**/*", (route) => (
    new URL(route.request().url()).origin === base ? route.continue() : route.abort()
  ));
  if (memberSession) {
    await context.addCookies([{
      name: "__Host-artex_seo_account", value: memberSession, url: base,
      secure: true, httpOnly: true, sameSite: "Strict",
    }]);
  }
  await context.addInitScript(({ token, language }) => {
    localStorage.setItem("artex_token", token);
    localStorage.setItem("artex.locale", language);
  }, { token, language });
  return context;
}

async function mutation(page, suffix, action, expected = 200) {
  const [response] = await Promise.all([
    page.waitForResponse((res) => res.url().endsWith(suffix) && ["PUT", "POST"].includes(res.request().method())),
    action(),
  ]);
  assert.equal(response.status(), expected, `${suffix} ${(await response.text()).slice(0, 200)}`);
  return response.json();
}

async function checkOverview(page, administrator) {
  const response = page.waitForResponse((res) => new URL(res.url()).pathname === "/api/seo/v1/overview");
  await page.goto(base + "/dashboard/");
  const loaded = await response;
  assert.equal(loaded.status(), 200);
  const overview = await loaded.json();
  assert.equal(new URL(loaded.url()).searchParams.has("site"), false);
  assert(overview.sites.some((row) => row.id === site));
  assert.equal(overview.sites.some((row) => row.id === "beta"), administrator);
  const dashboard = page.locator('[data-seo-slot="dashboard"]');
  await dashboard.getByRole("heading", { name: tr("SEO Overview"), exact: true }).waitFor();
  const scope = dashboard.getByRole("combobox", { name: "总览站点" });
  await scope.waitFor();
  assert.equal(await scope.inputValue(), "");
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
  if (administrator) {
    const filtered = page.waitForResponse((res) => {
      const url = new URL(res.url());
      return url.pathname === "/api/seo/v1/overview" && url.searchParams.get("site") === "beta";
    });
    await scope.selectOption("beta");
    const loadedSite = await filtered;
    assert.equal(loadedSite.status(), 200);
    const view = await loadedSite.json();
    assert.equal(view.totals.sites, 1);
    assert.equal(view.sites.length, overview.sites.length);
    assert(view.recent.every((record) => record.site_id === "beta"));
  }
}

async function siteOwner(browser) {
  const context = await newContext(browser, "seo-site-member", process.env.ARTEX_R505_UI_SESSION);
  try {
    const page = await context.newPage();
    page.setDefaultTimeout(14000);
    page.on("pageerror", (error) => console.error("Browser application error:", error.message));
    if (awaitingRecovery) {
      await page.goto(`${base}/function/tasks/detail/?site=${site}&id=${followup}`);
      const row = page.getByText(operation, { exact: true }).locator("..");
      await row.getByText(tr("delivery_unknown"), { exact: true }).waitFor();
      await row.getByText(tr("Attempts {count}").replace("{count}", "1"), { exact: true }).waitFor();
      await row.getByText(tr("Next attempt"), { exact: false }).waitFor();
      await row.getByText(tr("receipt_unavailable"), { exact: true }).waitFor();
      assert.equal(await row.getByText(tr("Published and verified"), { exact: true }).count(), 0);
      return;
    }
    await checkOverview(page, false);
    await page.goto(base + "/function/workspace/?site=" + site);
    const release = page.getByText(tr("Autonomous WordPress release"), { exact: true })
      .locator("xpath=ancestor::*[@data-slot='card'][1]");
    await release.getByText(tr("Release history"), { exact: true }).waitFor().catch(async (error) => {
      const body = await page.locator("main").innerText({ timeout: 2000 }).catch(() => "");
      throw new Error(`Release workspace at ${page.url()}: ${body.slice(0, 2800)}`, { cause: error });
    });
    await release.getByText(tr("Release monitoring"), { exact: true }).waitFor();
    const row = release.getByText(operation, { exact: true }).locator("..");
    await row.getByText(tr("verified"), { exact: true }).waitFor();
    await row.getByText(tr("Published and verified"), { exact: true }).waitFor();
    assert.equal(await row.getByRole("button", { name: tr("Reconcile release") }).count(), 0);
    await row.getByText(new RegExp(tr("Independent readback"))).waitFor();

    await page.getByText(tr("Compare content revisions"), { exact: true }).waitFor();
    await page.getByText(new RegExp(tr("Machine approval"))).first().waitFor();
    await page.getByText("model-seo_final_qa", { exact: false }).first().waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    assert.equal(await page.locator("html").getAttribute("lang"), language);
    if (width === 1440) {
      const wrongSite = await page.request.put(base + "/api/seo/v1/sites/beta/autonomous/release-policy", {
        headers: { Origin: base }, data: { expected_revision: 0, settings: { auto_publish_enabled: false } },
      });
      assert.equal(wrongSite.status(), 404);
      await mutation(page, "/revoke",
        () => page.getByRole("button", { name: tr("Revoke authorization"), exact: true }).click());
      await page.getByText(new RegExp(tr("Machine approval") + " · " + tr("Revoked"))).waitFor();
      await release.getByLabel("24 hours after release", { exact: true }).check();
      const saved = await mutation(page, "/release-policy",
        () => release.getByRole("button", { name: "Save release policy", exact: true }).click());
      assert.deepEqual(saved.settings.monitor_intervals_hours, [24]);
      await release.getByText(`Policy revision ${saved.revision} · Enabled`, { exact: true }).waitFor();
      const policy = await mutation(page, "/release-policy",
        () => release.getByRole("button", { name: tr("Disable automatic release") }).click());
      assert.equal(policy.settings.auto_publish_enabled, false);
      await release.getByText(new RegExp(tr("Disabled") + "$")).waitFor();
      await context.setOffline(true);
      await release.getByRole("button", { name: tr("Refresh"), exact: true }).click();
      await release.getByRole("alert").waitFor();
      await context.setOffline(false);
    }
    await page.goto(`${base}/function/tasks/detail/?site=${site}&id=${followup}`);
    await page.getByRole("heading", { name: tr("Stage dependencies") }).waitFor();
    await page.getByText("repair-3", { exact: true }).first().waitFor();
    await page.getByText(tr("Release history"), { exact: true }).waitFor();
    await page.getByText(operation, { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);

    await page.goto(`${base}/function/tasks/detail/?site=${site}&id=${initial}`);
    await page.getByText(tr("Release monitoring"), { exact: true }).waitFor();
    assert.equal(await page.getByRole("button", { name: tr("Pause"), exact: true }).count(), 0);
  } finally {
    await context.close();
  }
}

async function operator(browser) {
  const context = await newContext(browser, process.env.ARTEX_R505_UI_ADMIN);
  try {
    const page = await context.newPage();
    page.setDefaultTimeout(14000);

    await checkOverview(page, true);
    await page.goto(base + "/chat/?site=beta");
    const siteSelection = page.locator("#seo-site-selection");
    const goalTarget = page.getByLabel("目标站点", { exact: true });
    await goalTarget.waitFor();
    assert.equal(await siteSelection.inputValue(), "beta");
    assert.equal(await goalTarget.inputValue(), "");
    const targets = await goalTarget.locator("option").evaluateAll((options) => options.map((option) => option.value));
    assert(targets.includes(site));
    assert(targets.includes("beta"));
    assert.equal(await page.locator("#seo-goal").count(), 0);
    await page.goto(base + "/system/agents/?site=" + site);
    await page.getByText("seo_goal_analyzer", { exact: true }).waitFor();
    await page.getByRole("link", { name: "Manage model bindings" }).click();
    await page.getByRole("tab", { name: "SEO model bindings", exact: true }).click();
    await page.getByLabel("SEO role", { exact: true }).fill("seo_final_qa");
    const model = page.getByLabel("Primary profile", { exact: true });
    assert.match(await model.locator("option:checked").textContent(), /model-seo_final_qa/);
    const binding = await mutation(page, "/model-bindings/seo_final_qa",
      () => page.getByRole("tabpanel").getByRole("button", { name: "Save", exact: true }).click());
    assert.equal(binding.primary_profile_id, await model.inputValue());
    assert.equal(binding.revision, 2);

    await page.goto(base + "/function/workspace/?site=" + site);
    const betaWorkspace = page.waitForResponse((res) => res.url().endsWith("/api/seo/v1/sites/beta/autonomous"));
    const betaReleases = page.waitForResponse((res) => res.url().endsWith("/api/seo/v1/sites/beta/autonomous/releases"));
    await page.locator("#seo-site-selection").selectOption("beta");
    const beta = await (await betaWorkspace).json();
    const betaRelease = await (await betaReleases).json();
    assert.equal(beta.can_manage, true);
    assert.equal(beta.policy, null);
    assert.equal(betaRelease.can_configure, true);
    assert.equal(betaRelease.can_manage, false);
    assert.equal(betaRelease.releases?.length ?? 0, 0);
    await page.getByRole("button", { name: "Save policy", exact: true }).waitFor();
    assert.equal(await page.getByText(operation, { exact: true }).count(), 0);
    await page.locator("#seo-site-selection").selectOption(site);
    await page.getByText("Release history", { exact: true }).waitFor();

    await page.goto(base + "/chat/?site=beta");
    await goalTarget.selectOption(site);
    await page.locator("#seo-goal-kind").selectOption("workflow");
    await page.locator("#seo-goal").fill("R5 acceptance control");
    const task = await mutation(page, "/api/seo/v1/tasks",
      () => page.getByRole("button", { name: "Submit SEO goal", exact: true }).click(), 202);
    assert.equal(task.site_id, site);
    assert.equal(task.kind, "workflow");
    await page.goto(`${base}/function/tasks/detail/?site=${site}&id=${task.id}`);
    const paused = await mutation(page, "/control", () => page.getByRole("button", { name: "Pause", exact: true }).click());
    assert.equal(paused.runtime_state, "paused");
    const resumed = await mutation(page, "/control", () => page.getByRole("button", { name: "Resume", exact: true }).click());
    assert.notEqual(resumed.runtime_state, "paused");
    const cancelled = await mutation(page, "/control", () => page.getByRole("button", { name: "Cancel task", exact: true }).click());
    assert.equal(cancelled.runtime_state, "failed");
  } finally {
    await context.close();
  }
}

async function main() {
  const browser = await chromium.launch({ executablePath: process.env.ARTEX_WP_CHROMIUM || undefined, args: ["--no-sandbox", "--ignore-certificate-errors", "--disable-background-networking"] });
  try {
    await siteOwner(browser);
    if (width === 1440 && !awaitingRecovery) await operator(browser);
    console.log(`R6-01 ${width}px ${language} ${awaitingRecovery ? "waiting state" : "verified"} from Go, PostgreSQL and WordPress fixture records`);
  } finally {
    await browser.close();
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
