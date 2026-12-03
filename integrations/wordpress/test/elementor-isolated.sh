#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"

# Reuse the pinned WordPress, TLS and MariaDB fixture without running
# the unrelated Bridge acceptance suites a second time.
if [ "${1:-}" != "--inside" ]; then
  exec bash integrations/wordpress/test/isolated.sh bash integrations/wordpress/test/elementor-isolated.sh --inside
fi
fixture="$(dirname "${ARTEX_WP_FIXTURE_CERT:?Requires the isolated WordPress fixture}")"
prefix="artex-$(basename "$fixture" | tr '[:upper:]' '[:lower:]')"
readonly fixture prefix
readonly wp_cli_image='wordpress:cli-php8.3@sha256:fc50189ac8d3256891d0d964f8d80cf62189eb6262f53c7fd8bfc40debd71029'
readonly elementor_digest='e767e637b89254293a219d4a3e3f2db0140e392de18b027df1585cf90c4a3ed5'
readonly package="$fixture/elementor.4.4.2.zip"
passed=0
failed=0
skipped=0
finish() {
  local status="$?"
  if [ "$status" -ne 0 ] && [ "$failed" -eq 0 ]; then
    failed=1
    printf '%s\n' 'FAIL Elementor_fixture'
  fi
  printf 'Elementor checks: PASS=%d FAIL=%d SKIPPED=%d\n' "$passed" "$failed" "$skipped"
  trap - EXIT
  exit "$status"
}
trap finish EXIT
check_elementor() {
  local name="$1"
  shift
  if "$@"; then
    passed=$((passed + 1))
    printf 'PASS %s\n' "$name"
  else
    failed=$((failed + 1))
    printf 'FAIL %s\n' "$name"
    return 1
  fi
}
download_elementor() {
  if [ -n "${ARTEX_WP_ELEMENTOR_ZIP:-}" ]; then
    cp "$ARTEX_WP_ELEMENTOR_ZIP" "$package" || return
  else
    curl -fLsS --retry 2 --retry-all-errors --max-time 60 https://downloads.wordpress.org/plugin/elementor.4.4.2.zip -o "$package" || return
  fi
  printf '%s  %s\n' "$elementor_digest" "$package" | shasum -a 256 -c - || return
  docker cp "$package" "$prefix-wp:/var/www/html/wp-content/elementor-fixture.zip" || return
  docker cp integrations/wordpress/test/elementor-native.php "$prefix-wp:/var/www/html/wp-content/elementor-fixture.php"
}
wp() {
  docker run --rm --network "$prefix" --user 33:33 --volumes-from "$prefix-wp" \
    -e WORDPRESS_DB_HOST="$prefix-db" -e WORDPRESS_DB_USER=wordpress \
    -e WORDPRESS_DB_PASSWORD=fixture-db -e WORDPRESS_DB_NAME=wordpress \
    -e "WORDPRESS_CONFIG_EXTRA=require '/var/www/html/wp-content/.artex-fixture-config.php';
define('WP_HOME', 'https://wp.r4.test');
define('WP_SITEURL', 'https://wp.r4.test');
define('WP_ENVIRONMENT_TYPE', 'local');
define('WP_HTTP_BLOCK_EXTERNAL', true);
define('DISABLE_WP_CRON', true);" "$wp_cli_image" wp "$@"
}
seed_elementor() {
  wp eval-file /var/www/html/wp-content/elementor-fixture.php seed | tee "$fixture/elementor-seed.log"
}
configure_elementor_pilot() {
  docker exec -i "$prefix-wp" sh -c 'cat >> /var/www/html/wp-content/.artex-fixture-config.php' <<'PHP' || return
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);
define('ARTEXSEO_BRIDGE_ELEMENTOR_DEPLOYMENTS', true);
define('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES', array(array('object_type' => 'page', 'prefix' => '/', 'fields' => array('content'))));
PHP
  wp user remove-cap fixture-pilot upload_files || return
  wp role create artexseo-elementor-fixture 'ARTEXSEO Elementor Fixture' || return
  wp cap add artexseo-elementor-fixture read edit_posts edit_pages artexseo_discover_templates artexseo_update_managed_objects || return
  wp user set-role fixture-pilot artexseo-elementor-fixture || return
  docker exec "$prefix-wp" mkdir -p /var/www/html/wp-content/mu-plugins || return
  docker cp integrations/wordpress/test/elementor-native-fault.php "$prefix-wp:/var/www/html/wp-content/mu-plugins/elementor-native-fault.php" || return
  wp option update artexseo_fixture_elementor_native_saves 0
}
preview_elementor() {
  wp eval-file /var/www/html/wp-content/elementor-fixture.php plan "$1" > "$fixture/elementor-plan.log" || return
  awk '/^{.*"target_version":/ {print; exit}' "$fixture/elementor-plan.log" > "$ARTEX_WP_ELEMENTOR_PLAN"
  test -s "$ARTEX_WP_ELEMENTOR_PLAN"
}
signed_elementor() {
  ARTEX_WP_ELEMENTOR_PHASE="$1" go test -race ./internal/wordpress -run '^TestWordPressR604ElementorDeployment$' -count=1 -v
}
observe_shared_elementor() {
  local library
  library="$(wp eval-file /var/www/html/wp-content/elementor-fixture.php shared | awk '/^[1-9][0-9]*$/ {print}')" || return
  test -n "$library" || return
  export ARTEX_WP_ELEMENTOR_LIBRARY_ID="$library"
  export ARTEX_WP_ELEMENTOR_LIBRARY_BASE="$fixture/elementor-library-base"
  ARTEX_WP_ELEMENTOR_LIBRARY_PHASE=baseline signed_elementor shared || return
  wp eval-file /var/www/html/wp-content/elementor-fixture.php shared-edit "$library" updated || return
  ARTEX_WP_ELEMENTOR_LIBRARY_PHASE=updated signed_elementor shared || return
  wp eval-file /var/www/html/wp-content/elementor-fixture.php shared-edit "$library" restored || return
  ARTEX_WP_ELEMENTOR_LIBRARY_PHASE=restored signed_elementor shared
}
native_save_count() {
  local count
  count="$(wp option get artexseo_fixture_elementor_native_saves | awk '/^[0-9]+$/ {print; exit}')" || return
  test "$count" = "$1"
}
export ARTEX_WP_ELEMENTOR_PLAN="$fixture/elementor-plan.json"
export ARTEX_WP_ELEMENTOR_WIRE_PLAN="$fixture/elementor-wire-plan.json"
export ARTEX_WP_ELEMENTOR_ORIGINAL="$fixture/elementor-original.json"
check_elementor Elementor_package_digest download_elementor
check_elementor Elementor_PHP_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-elementor.php
check_elementor Elementor_activate wp plugin install /var/www/html/wp-content/elementor-fixture.zip --activate
check_elementor Elementor_pilot_scope configure_elementor_pilot
check_elementor Elementor_fixture_seed seed_elementor
object="$(awk '/^[1-9][0-9]*$/ {print; exit}' "$fixture/elementor-seed.log")"
test -n "$object"
if [ -n "${2:-}" ]; then
  case "$2" in
    --runtime-preview|--runtime-target)
      # shellcheck source=integrations/wordpress/test/elementor-runtime-site.sh
      source integrations/wordpress/test/elementor-runtime-site.sh
      exit
      ;;
    *) exit 2 ;;
  esac
fi
check_elementor Elementor_public_baseline node integrations/wordpress/test/elementor-browser.cjs "$object" original
check_elementor Elementor_native_preflight_and_conflicts preview_elementor "$object"
check_elementor Elementor_signed_read_and_preflight signed_elementor plan
check_elementor Elementor_no_save_during_preflight native_save_count 0
wp option update artexseo_fixture_elementor_css_unavailable 1
check_elementor Elementor_signed_deployment_and_pending_resources signed_elementor publish
wp option delete artexseo_fixture_elementor_css_unavailable
check_elementor Elementor_original_receipt_resource_recovery signed_elementor reconcile
check_elementor Elementor_one_native_publish native_save_count 1
check_elementor Elementor_updated_editor_and_public node integrations/wordpress/test/elementor-browser.cjs "$object" updated
wp eval-file /var/www/html/wp-content/elementor-fixture.php unlock "$object"
check_elementor Elementor_signed_native_restore signed_elementor restore
check_elementor Elementor_one_native_restore native_save_count 2
check_elementor Elementor_restored_editor_and_public node integrations/wordpress/test/elementor-browser.cjs "$object" restored
check_elementor Elementor_Core_library_read_only_dependencies observe_shared_elementor
