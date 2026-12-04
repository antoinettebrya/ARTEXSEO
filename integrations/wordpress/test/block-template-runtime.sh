# shellcheck shell=bash

setup_block_runtime_fixture() {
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
  docker exec -i "$prefix-wp" sh -c 'mkdir -p /var/www/html/wp-content/mu-plugins && cat > /var/www/html/wp-content/mu-plugins/artex-block-runtime-fault.php' <<'PHP'
<?php
if (wp_get_environment_type() === 'local') {
    add_action('template_redirect', static function (): void {
        if (!is_front_page() || get_stylesheet() !== 'artex-runtime-block' || get_option('artex_fixture_block_render_fault') !== '1') {
            return;
        }
        $target = get_block_template('artex-runtime-block//front-page', 'wp_template');
        if ($target && $target->wp_id > 0) {
            wp_die('Isolated fixture front-end rendering failure', '', array('response' => 500));
        }
    }, -100);
}
PHP
}

run_large_template_fixture() {
  set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED', true);
define('ARTEXSEO_BRIDGE_TEMPLATE_MAX_IMPACT_ROUTES', 512);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DIRECTORY', array(
  'theme' => 'artex-runtime-block', 'kinds' => array('wp_template', 'wp_template_part'), 'create_override' => true
));"
  local selection='^TestWordPressTemplateLargeBatchRuntime$'
  local scenario="${1:-}" go_result=0 timeout=10h
  if [ -n "$scenario" ]; then
    selection="$selection/^$scenario\$"
    timeout=3h20m
  fi
  if ARTEX_WP_LARGE_TEMPLATE_CASES=1 ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED=1 \
      go test -json -race -p 1 -count=1 -timeout="$timeout" ./server \
      -run "$selection" > "$fixture/template-large-batch-tests.json"; then
    go_result=0
  else
    go_result=$?
  fi
  python3 integrations/wordpress/test/go-results.py "$fixture/template-large-batch-tests.json" "$results" "$go_result" template-large-batch-runtime "$scenario"
}

if [ "${ARTEX_WP_FIXTURE_MODE:-}" = large-template ]; then
  setup_block_runtime_fixture
  run_large_template_fixture "$ARTEX_WP_LARGE_TEMPLATE_SCENARIO"
  return
fi

shared_block_runtime_expected=0
if [ "${ARTEX_WP_FIXTURE_REQUIRE_BROWSER:-0}" != 1 ] && [ "${ARTEX_WP_LARGE_TEMPLATE_CASES:-0}" != 1 ] &&
    ! node -e 'require.resolve("playwright")' >/dev/null 2>&1; then
  record SKIPPED shared-native-block-runtime
else
  setup_block_runtime_fixture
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
  source integrations/wordpress/test/block-template-directory-policy.sh
  set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DIRECTORY', array(
  'theme' => 'artex-runtime-block', 'kinds' => array('wp_template', 'wp_template_part'), 'create_override' => true
));"
  if ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED=1 go test -json -race -p 1 -count=1 ./server \
      -run '^TestWordPressTemplateDirectoryRuntime$' > "$fixture/template-directory-tests.json"; then
    go_result=0
  else
    go_result=$?
  fi
  python3 integrations/wordpress/test/go-results.py "$fixture/template-directory-tests.json" "$results" "$go_result" template-directory-runtime
  if ARTEX_WP_FIXTURE_NATIVE_BLOCK_RUNTIME_REQUIRED=1 go test -json -race -p 1 -count=1 -timeout=22m ./server \
      -run '^TestWordPressTemplateBatchRuntime$' > "$fixture/template-batch-tests.json"; then
    go_result=0
  else
    go_result=$?
  fi
  python3 integrations/wordpress/test/go-results.py "$fixture/template-batch-tests.json" "$results" "$go_result" template-batch-runtime
  shared_block_runtime_expected=14
  if [ "${ARTEX_WP_LARGE_TEMPLATE_CASES:-0}" = 1 ]; then
    run_large_template_fixture
    shared_block_runtime_expected=17
  fi
fi
