# shellcheck shell=bash
shared_block_runtime_expected=0
if [ "${ARTEX_WP_FIXTURE_REQUIRE_BROWSER:-0}" != 1 ] && ! node -e 'require.resolve("playwright")' >/dev/null 2>&1; then
  record SKIPPED shared-native-block-runtime
else
  wp eval "$(cat <<'PHP'
$root = get_theme_root() . '/artex-runtime-block';
mkdir($root); mkdir($root . '/templates'); mkdir($root . '/parts');
file_put_contents($root . '/style.css', "/*\nTheme Name: ARTEX Runtime Block\nVersion: 2.0\n*/\n");
file_put_contents($root . '/theme.json', '{"version":3}');
$body = <<<'BLOCK'
<!-- wp:template-part {"slug":"header"} /-->
<!-- wp:group {"tagName":"main"} -->
<main class="wp-block-group"><!-- wp:heading {"level":1} -->
<h1 class="wp-block-heading">原标题原生区块</h1>
<!-- /wp:heading -->
<!-- wp:paragraph -->
<p>站点本身的真实说明不能改变。</p>
<!-- /wp:paragraph --></main>
<!-- /wp:group -->
BLOCK;
file_put_contents($root . '/templates/index.html', $body);
file_put_contents($root . '/templates/front-page.html', $body);
file_put_contents($root . '/parts/header.html', '<!-- wp:navigation {"overlayMenu":"never"} --><!-- wp:navigation-link {"label":"首页","url":"/"} /--><!-- /wp:navigation -->');
wp_clean_themes_cache();
$home = wp_insert_post(array('post_type'=>'page','post_status'=>'publish','post_title'=>'原站首页','post_name'=>'runtime-block-home'), true);
if (is_wp_error($home) || !$home) { WP_CLI::error('Could not seed shared template homepage'); }
update_option('show_on_front', 'page');
update_option('page_on_front', $home);
PHP
)"
  wp theme activate artex-runtime-block
  set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS', array(
  array('kind' => 'wp_template', 'block_id' => 'artex-runtime-block//front-page', 'create_override' => true)
));"
  if ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED=1 go test -json -race -p 1 -count=1 ./server \
      -run '^TestWordPress(NativeBlockSharedRuntime|TemplateResponsivePublicProof)$' > "$fixture/shared-native-block-tests.json"; then
    go_result=0
  else
    go_result=$?
  fi
  python3 integrations/wordpress/test/go-results.py "$fixture/shared-native-block-tests.json" "$results" "$go_result" shared-native-block-runtime
  shared_block_runtime_expected=1
fi
