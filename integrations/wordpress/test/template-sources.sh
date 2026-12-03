# shellcheck shell=bash
# Runs after the regular Bridge fixture cases. Themes are changed only here.
wp cap add artexseo-release artexseo_discover_templates
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);"
export ARTEX_WP_FIXTURE_TEMPLATE_REQUIRED=1
if go test -json -race -p 1 -count=1 ./internal/wordpress -run '^TestWordPressR604TemplateSources$' > "$fixture/template-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/template-tests.json" "$results" "$go_result" template-sources
