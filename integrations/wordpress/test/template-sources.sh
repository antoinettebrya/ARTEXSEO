# shellcheck shell=bash
# Runs after the regular Bridge fixture cases. Themes are changed only here.
docker exec "$prefix-wp" mkdir -p /var/www/html/wp-content/mu-plugins
docker cp integrations/wordpress/test/block-template-preview.php "$prefix-wp:/var/www/html/wp-content/mu-plugins/artex-block-preview.php"
check PHP_block_template_preview_fixture docker exec --user 33:33 "$prefix-wp" php -l /var/www/html/wp-content/mu-plugins/artex-block-preview.php
wp cap add artexseo-release artexseo_discover_templates artexseo_deploy_block_templates
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED', true);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS', array(
  array('kind' => 'wp_template', 'block_id' => 'artex-source-block//front-page', 'create_override' => true),
  array('kind' => 'wp_template_part', 'block_id' => 'artex-source-block//header', 'create_override' => true)
));"
export ARTEX_WP_FIXTURE_TEMPLATE_REQUIRED=1
export ARTEX_WP_FIXTURE_TEMPLATE_DEPLOY_REQUIRED=1
export ARTEX_WP_FIXTURE_FILE_TEMPLATE_DEPLOY_REQUIRED=1
if go test -json -race -p 1 -count=1 ./internal/wordpress -run '^TestWordPressR604TemplateSources$' > "$fixture/template-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/template-tests.json" "$results" "$go_result" template-sources
# shellcheck source=integrations/wordpress/test/block-template-runtime.sh
source integrations/wordpress/test/block-template-runtime.sh
