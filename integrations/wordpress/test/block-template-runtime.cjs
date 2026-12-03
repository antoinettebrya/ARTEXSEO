const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const { chromium } = require("playwright");
const { readPublicStyles, readStyles } = require("./template-public-style.cjs");

const digest = (value) => createHash("sha256").update(value).digest("hex");
const origin = "https://wp.r4.test";
async function main() {
  const request = JSON.parse(fs.readFileSync(0, "utf8"));
  if (request.contract_version === "WordPressThemePublicStyle@1") {
    process.stdout.write(JSON.stringify(await readPublicStyles(request, process.env.ARTEX_WP_FIXTURE_ADDR, origin, ["/", "/impact-article/"], "wp-fixture")));
    return;
  }
  const block = request.native_block;
  assert.equal(request.contract_version, "WordPressThemePreview@1");
  assert.equal(request.stylesheet, "artex-runtime-block");
  assert.deepEqual(request.routes, ["/"]);
  assert.equal(block.block_id, "artex-runtime-block//front-page");
  const bodyHash = digest(request.native_patch);
  assert.deepEqual(request.changed_files, [{path:"template.html",sha256:bodyHash}]);
  const encoded = Buffer.from(request.native_patch).toString("base64");
  const build = execFileSync(process.env.ARTEX_WP_FIXTURE_RELEASE_CLI, ["eval", `
$base_theme = 'artex-runtime-block';
$preview_theme = 'artex-block-runtime-preview';
$base = get_theme_root() . '/' . $base_theme;
$preview = get_theme_root() . '/' . $preview_theme;
if (!is_dir($preview)) { mkdir($preview); mkdir($preview . '/templates'); mkdir($preview . '/parts'); }
foreach (array('style.css','theme.json','templates/index.html','templates/front-page.html','parts/header.html') as $file) {
    if (!copy($base . '/' . $file, $preview . '/' . $file)) { WP_CLI::error('Could not stage theme'); }
}
$source = get_block_template($base_theme . '//front-page', 'wp_template');
$original = $source->wp_id ? get_post_field('post_content', $source->wp_id, 'raw') : file_get_contents($base . '/templates/front-page.html');
$candidate = base64_decode('${encoded}', true);
if (!artexseo_block_template_update_valid($original, $candidate)) { WP_CLI::error('Native block contract failed'); }
$id = wp_insert_post(array('post_type'=>'wp_template','post_status'=>'publish','post_title'=>'Isolated runtime preview',
    'post_name'=>'fixture-runtime-front-page','post_content'=>wp_slash($candidate)), true);
if (is_wp_error($id) || !$id) { WP_CLI::error('Could not save native staging revision'); }
wp_set_object_terms($id, $preview_theme, 'wp_theme');
global $wpdb;
$wpdb->update($wpdb->posts, array('post_name'=>'front-page'), array('ID'=>$id));
clean_post_cache($id);
wp_clean_themes_cache();
echo wp_json_encode(array('wordpress'=>get_bloginfo('version'),'validator'=>'native-block-update',
    'source'=>hash('sha256', $original),'candidate'=>hash('sha256', get_post_field('post_content',$id,'raw'))));
`], {encoding:"utf8"});
  const built = JSON.parse(build);
  assert.equal(built.source, block.source_sha256);
  assert.equal(built.candidate, bodyHash);
  const address = process.env.ARTEX_WP_FIXTURE_ADDR;
  assert.match(address || "", /^127\.0\.0\.1:\d+$/);
  const browser = await chromium.launch({
    executablePath: process.env.ARTEX_WP_CHROMIUM || undefined,
    args: ["--no-sandbox","--disable-background-networking","--proxy-server=direct://","--host-resolver-rules=MAP wp.r4.test " + address],
  });
  try {
    const context = await browser.newContext({ignoreHTTPSErrors:true});
    await context.route("**/*", (route) => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
    const publicPage = await context.newPage();
    assert.equal((await publicPage.goto(origin + "/")).status(), 200);
    assert.equal(await publicPage.getByRole("heading",{name:"原标题原生区块"}).count(),1);
    await context.close();
    const captures = [];
    for (const width of [1440,412]) {
      const preview = await browser.newContext({viewport:{width,height:920},deviceScaleFactor:1,ignoreHTTPSErrors:true,
        extraHTTPHeaders:{"X-Artex-Fixture-Block-Preview":"isolated-runtime-preview"}});
      await preview.route("**/*", (route) => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
      const page = await preview.newPage();
      const response = await page.goto(origin + "/", {waitUntil:"load"});
      assert.equal(response.status(),200);
      assert.equal(response.headers()["x-artex-fixture-block-source"], "artex-block-runtime-preview//front-page");
      assert.equal(response.headers()["x-artex-fixture-block-hash"],bodyHash);
      assert.equal(await page.getByRole("heading",{name:"共享流程更新区块"}).count(),1);
      assert.equal(new URL(await page.getByRole("link",{name:"首页",exact:true}).getAttribute("href"),origin).href,origin+"/");
      assert.equal(await page.locator('meta[name="robots"][content*="noindex"]').count(),0);
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
      const body = await page.locator("main").evaluate((element) => {
        const text = [];
        const walker = document.createTreeWalker(element,NodeFilter.SHOW_TEXT);
        while(walker.nextNode()) text.push(walker.currentNode.textContent);
        return text.join(" ").trim().split(/\s+/u).join(" ");
      });
      assert.ok(body.includes("共享流程更新区块"));
      const screenshot = await page.screenshot({fullPage:true,animations:"disabled"});
      captures.push({route:"/",width,template_sha256:bodyHash,public_body_sha256:digest(body),
        public_html:(await response.body()).toString("utf8"),screenshot:screenshot.toString("base64"),
        computed_styles:await readStyles(page, request.style_probes)});
      await preview.close();
    }
    process.stdout.write(JSON.stringify({contract_version: request.contract_version,candidate_sha256:request.candidate_sha256,
      impact_manifest_sha256:request.impact_manifest_sha256,
      target_manifest_sha256:request.target_manifest_sha256, wordpress_version:built.wordpress, static_validation_sha256:digest(build),
      checks:["block_schema","native_template","content","navigation","indexing"], captures}));
  } finally {
    await browser.close();
  }
}
main().catch((err) => {console.error(err);process.exitCode=1;});
