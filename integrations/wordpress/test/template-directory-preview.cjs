const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const { chromium } = require("playwright");
const { readPublicStyles, readStyles } = require("./template-public-style.cjs");

const origin = "https://wp.r4.test";
const site = "wp-fixture";
const routes = ["/", "/template-directory-entry/"];
const batchRoutes = Array.from({ length: 25 }, (_, i) => `/shared-batch-${String(i + 1).padStart(2, "0")}/`);
const largeBatchRoutes = Array.from({ length: 512 }, (_, i) => `/shared-large-${String(i + 1).padStart(3, "0")}/`);
const baseTheme = "artex-runtime-block";
const previewTheme = "artex-directory-preview";
const subjects = {
  "front-page": {kind: "wp_template", text: "目录流程更新首页", routes: ["/"]},
  index: {kind: "wp_template", text: "目录流程更新内页", routes: ["/template-directory-entry/"]},
  header: {kind: "wp_template_part", text: "目录流程更新公用页眉", routes},
  "batch-header": {kind: "wp_template_part", text: "跨批发布共用说明", routes: batchRoutes},
  "large-batch-header": {kind: "wp_template_part", text: "跨批发布共用说明", routes: largeBatchRoutes},
};
const digest = (value) => createHash("sha256").update(value).digest("hex");

async function main() {
  const request = JSON.parse(fs.readFileSync(0, "utf8"));
  const address = process.env.ARTEX_WP_FIXTURE_ADDR;
  assert.match(address || "", /^127\.0\.0\.1:\d+$/);
  if (request.contract_version === "WordPressThemePublicStyle@1") {
    const result = await readPublicStyles(request, address, origin, [...routes, ...batchRoutes, ...largeBatchRoutes], site);
    if (batchRoutes.includes(request.route)) {
      for (const { width, computed_styles: styles } of result.frames) {
        const empty = styles.filter(({ missing, value, property }) => !missing && value === "" && !property.startsWith("attribute-"));
        if (empty.length) console.error("Invalid empty style observations", request.route, width, empty);
      }
    }
    process.stdout.write(JSON.stringify(result));
    return;
  }
  assert.equal(request.contract_version, "WordPressThemePreview@1");
  assert.equal(request.site_id, site);
  assert.equal(request.stylesheet, baseTheme);
  const block = request.native_block;
  const slug = block.block_id.split("//")[1];
  assert.ok(Object.hasOwn(subjects, slug));
  const subject = subjects[slug];
  assert.equal(block.kind, subject.kind);
  assert.equal(block.block_id, baseTheme + "//" + slug);
  const largeBatch = slug === "large-batch-header";
  const batched = largeBatch || slug === "batch-header";
  if (batched) {
    const scopes = largeBatch ? [257, 512] : [25];
    assert.ok(scopes.some((count) => {
      for (let start = 0; start < count; start += 12) {
        const batch = subject.routes.slice(start, Math.min(start + 12, count));
        if (JSON.stringify(request.routes) === JSON.stringify(batch)) return true;
      }
      return false;
    }), "exact frozen runtime batch");
  } else {
    assert.deepEqual(request.routes, subject.routes);
  }
  const bodyHash = digest(request.native_patch);
  assert.deepEqual(request.changed_files, [{ path: "template.html", sha256: bodyHash }]);
  const encoded = Buffer.from(request.native_patch).toString("base64");
  const result = execFileSync(process.env.ARTEX_WP_FIXTURE_RELEASE_CLI, ["eval", `
$base = get_theme_root() . '/${baseTheme}';
$preview = get_theme_root() . '/${previewTheme}';
$theme = '${previewTheme}';
if (!is_dir($preview)) {
    mkdir($preview);
    mkdir($preview . '/templates');
    mkdir($preview . '/parts');
}
foreach (array('style.css', 'theme.json') as $file) {
    if (!copy($base . '/' . $file, $preview . '/' . $file)) { WP_CLI::error('Could not stage theme'); }
}
foreach (get_posts(array('post_type'=>array('wp_template','wp_template_part'), 'post_status'=>'any', 'numberposts'=>-1,
    'tax_query'=>array(array('taxonomy'=>'wp_theme','field'=>'slug','terms'=>$theme)))) as $old) {
    wp_delete_post($old->ID, true);
}
foreach (array('front-page'=>'templates','index'=>'templates','header'=>'parts'
    ${batched ? `,'page'=>'templates','${slug}'=>'parts'` : ""}) as $name=>$directory) {
    $type = $directory === 'parts' ? 'wp_template_part' : 'wp_template';
    $source = get_block_template('${baseTheme}//' . $name, $type);
    $file = $directory . '/' . $name . '.html';
    $raw = $source && $source->wp_id ? get_post_field('post_content', $source->wp_id, 'raw') : file_get_contents($base . '/' . $file);
    if (!is_string($raw) || $raw === '' || file_put_contents($preview . '/' . $file, $raw) === false) {
        WP_CLI::error('Missing current native template');
    }
}
$original = file_get_contents($preview . '/${subject.kind === "wp_template_part" ? "parts" : "templates"}/${slug}.html');
$candidate = base64_decode('${encoded}', true);
if (!artexseo_block_template_update_valid($original, $candidate)) { WP_CLI::error('Native block contract failed'); }
$post_id = wp_insert_post(array('post_type'=>'${subject.kind}', 'post_status'=>'publish',
    'post_title'=>'Directory preview object', 'post_name'=>'fixture-directory-preview-${slug}', 'post_content'=>wp_slash($candidate)), true);
if (is_wp_error($post_id) || !$post_id) { WP_CLI::error('Could not save native staging revision'); }
wp_set_object_terms($post_id, $theme, 'wp_theme');
if ('${subject.kind}' === 'wp_template_part') {
    $part = get_block_template('${baseTheme}//${slug}', 'wp_template_part');
    wp_set_object_terms($post_id, $part->area ?: WP_TEMPLATE_PART_AREA_UNCATEGORIZED, 'wp_template_part_area');
}
global $wpdb;
$wpdb->update($wpdb->posts, array('post_name'=>'${slug}'), array('ID'=>$post_id));
clean_post_cache($post_id);
wp_clean_themes_cache();
echo wp_json_encode(array('wordpress'=>get_bloginfo('version'), 'source'=>hash('sha256', $original),
    'candidate'=>hash('sha256', get_post_field('post_content', $post_id, 'raw'))));
`], { encoding: "utf8" });
  const archive = JSON.parse(result);
  assert.equal(archive.source, block.source_sha256);
  assert.equal(archive.candidate, bodyHash);

  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox", "--disable-background-networking", "--proxy-server=direct://",
      "--host-resolver-rules=MAP wp.r4.test " + address],
  });
  try {
    const captures = [];
    for (const width of [1440, 412]) {
      const context = await browser.newContext({
        viewport: { width, height: largeBatch ? 240 : batched ? 360 : 920 }, deviceScaleFactor: 1, ignoreHTTPSErrors: true,
        extraHTTPHeaders: { "X-Artex-Fixture-Block-Preview": "isolated-directory-preview" },
      });
      await context.route("**/*", (route) =>
        new URL(route.request().url()).origin === origin && ["GET", "HEAD"].includes(route.request().method())
          ? route.continue() : route.abort());
      for (const route of request.routes) {
        const page = await context.newPage();
        const response = await page.goto(origin + route, { waitUntil: "load" });
        assert.equal(response?.status(), 200);
        assert.equal(page.url(), origin + route);
        assert.equal(await page.getByText(subject.text, { exact: true }).count(), 1);
        if (largeBatch) {
          const pageNumber = Number(route.match(/^\/shared-large-(\d+)\/$/)[1]);
          const title = `真实页面 ${String(pageNumber).padStart(3, "0")}`;
          assert.equal(await page.getByRole("heading", { level: 1, name: title, exact: true }).count(), 1);
        }
        const rejectedRoute = largeBatch ? largeBatchRoutes[256] : batchRoutes.at(-1);
        if (route === rejectedRoute && await page.getByText("跨批预览拒绝夹具", { exact: true }).count() === 1) {
          process.stdout.write(JSON.stringify({ contract_version: request.contract_version, candidate_sha256: request.candidate_sha256,
            target_manifest_sha256: request.target_manifest_sha256, impact_manifest_sha256: request.impact_manifest_sha256,
            failures: [{ route, check: "render", detail: "最后一批渲染包含夹具禁止的正文" }] }));
          return;
        }
        assert.equal(await page.locator('meta[name="robots"][content*="noindex"]').count(), 0);
        assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
        const screenshot = await page.screenshot({ fullPage: true, animations: "disabled" });
        captures.push({ route, width, template_sha256: bodyHash, public_html: (await response.body()).toString("utf8"),
          screenshot: screenshot.toString("base64"), computed_styles: await readStyles(page, request.style_probes) });
        await page.close();
      }
      await context.close();
    }
    process.stdout.write(JSON.stringify({ contract_version: request.contract_version, candidate_sha256: request.candidate_sha256,
      target_manifest_sha256: request.target_manifest_sha256, impact_manifest_sha256: request.impact_manifest_sha256,
      wordpress_version: archive.wordpress, static_validation_sha256: digest(result),
      checks: ["block_schema", "native_template", "content", "navigation", "indexing"], captures }));
  } finally {
    await browser.close();
  }
}

main().catch((failure) => { console.error(failure); process.exitCode = 1; });
