#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
fixture_mode="${ARTEX_WP_FIXTURE_MODE:-}"
case "$fixture_mode" in
  "") ;;
  rc1)
    export ARTEX_WP_FIXTURE_REQUIRED=1 ARTEX_TEST_REQUIRE_POSTGRES=1
    : "${ARTEX_PG_DSN:?A disposable PostgreSQL DSN is required}"
    ;;
  classic-batches|large-template)
    export ARTEX_WP_FIXTURE_REQUIRE_BROWSER=1 ARTEX_TEST_REQUIRE_POSTGRES=1
    : "${ARTEX_PG_DSN:?A disposable PostgreSQL DSN is required}"
    node -e 'require.resolve("playwright")'
    if [ "$fixture_mode" = large-template ]; then
      case "${ARTEX_WP_LARGE_TEMPLATE_SCENARIO:-}" in
        257_whole_scope|257_last_preview_blocked|512_later_public_mismatch) ;;
        *) printf '%s\n' 'A required large-template scenario must be selected' >&2; exit 64 ;;
      esac
    fi
    ;;
  *) printf '%s\n' 'Unknown WordPress fixture mode' >&2; exit 64 ;;
esac
fixture="$(mktemp -d "${RUNNER_TEMP:-/tmp}/artex-r402.XXXXXX")"
mkdir -m 0755 "$fixture/theme-store"
prefix="artex-$(basename "$fixture" | tr '[:upper:]' '[:lower:]')"
host="wp.r4.test"
# WordPress 7.1.5 with PHP 8.3.37, verified in R4-01.
readonly wp_image='wordpress@sha256:9b46af6a41fd0dcb2e5cf85033a6350d05010356847ede1cfcac5cf94292eb26'
readonly db_image='mariadb:11.4.13@sha256:a8992b5e5404d11e03c54a31d0c1bdea3fd116d283aa6d1a627551f29045309b'
# The CLI tag specifies PHP 8.3. Its digest pins the exact CLI image.
readonly wp_cli_image='wordpress:cli-php8.3@sha256:fc50189ac8d3256891d0d964f8d80cf62189eb6262f53c7fd8bfc40debd71029'
readonly redis_image='redis:7.4.7-alpine@sha256:02f2cc4882f8bf87c79a220ac958f58c700bdec0dfb9b9ea61b62fb0e8f1bfcf'
results="$fixture/results"
touch "$results"
record() {
  printf '%s %s\n' "$1" "$2" | tee -a "$results"
}
check() {
  local name="$1"
  shift
  if "$@"; then
    record PASS "$name"
  else
    record FAIL "$name"
    return 1
  fi
}
proxy_pid=""
cleanup() {
  if [ -n "$proxy_pid" ]; then kill "$proxy_pid" 2>/dev/null || true; fi
  docker rm -fv "$prefix-wp" "$prefix-db" "$prefix-redis" "$prefix-theme-worker" >/dev/null 2>&1 || true
  docker volume rm "$prefix-theme-store" >/dev/null 2>&1 || true
  docker network rm "$prefix" >/dev/null 2>&1 || true
  rm -rf -- "$fixture"
}
finish() {
  local rc=$?
  trap - EXIT
  if [ "$rc" -ne 0 ] && ! awk '$1=="FAIL" {fail=1} END {exit !fail}' "$results"; then
    record FAIL "Isolated_WordPress_suite"
  fi
  awk '{count[$1]++} END {printf "WordPress checks: PASS=%d FAIL=%d SKIPPED=%d\n", count["PASS"], count["FAIL"], count["SKIPPED"]}' "$results"
  cleanup
  exit "$rc"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
key="$(openssl rand -base64 32)"
docker network create "$prefix" >/dev/null
docker volume create "$prefix-theme-store" >/dev/null
docker run -d --name "$prefix-db" --network "$prefix" \
  -e MARIADB_ROOT_PASSWORD=fixture-mariadb -e MARIADB_DATABASE=wordpress \
  -e MARIADB_USER=wordpress -e MARIADB_PASSWORD=fixture-db "$db_image" >/dev/null
for _ in {1..45}; do
  if docker exec "$prefix-db" healthcheck.sh --connect --innodb_initialized >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$prefix-db" healthcheck.sh --connect --innodb_initialized
docker run -d --name "$prefix-wp" --network "$prefix" -p 127.0.0.1::80 \
  -v "$prefix-theme-store:/artex-theme-store:ro" \
  -e WORDPRESS_DB_HOST="$prefix-db" -e WORDPRESS_DB_USER=wordpress -e WORDPRESS_DB_PASSWORD=fixture-db \
  -e WORDPRESS_DB_NAME=wordpress -e WORDPRESS_DB_CHARSET=utf8mb4 \
  -e "WORDPRESS_CONFIG_EXTRA=require '/var/www/html/wp-content/.artex-fixture-config.php';
if (!defined('ARTEXSEO_PILOT_USER_ID')) { define('ARTEXSEO_PILOT_USER_ID', 2); }
define('ARTEXSEO_BRIDGE_KEY', '$key');
define('WP_HOME', 'https://$host');
define('WP_SITEURL', 'https://$host');
define('WP_ENVIRONMENT_TYPE', 'local');
define('WP_HTTP_BLOCK_EXTERNAL', true);
define('DISABLE_WP_CRON', true);
if ((\$_SERVER['HTTP_X_FORWARDED_PROTO'] ?? '') === 'https') { \$_SERVER['HTTPS'] = 'on'; }" \
  "$wp_image" >/dev/null
wp_port="$(docker port "$prefix-wp" 80)"
wp_port="${wp_port##*:}"
for _ in {1..45}; do
  if curl -sS --max-time 2 -o /dev/null "http://127.0.0.1:$wp_port/wp-includes/version.php" 2>/dev/null; then break; fi
  sleep 1
done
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
set_bridge_config() {
  docker exec -i "$prefix-wp" sh -c 'cat > /var/www/html/wp-content/.artex-fixture-config.php' <<EOF
<?php
define('WP_REDIS_HOST', '$prefix-redis');
define('WP_REDIS_CLIENT', 'predis');
define('WP_REDIS_TIMEOUT', 1);
define('WP_REDIS_READ_TIMEOUT', 1);
$1
EOF
}
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');"
wp core install --url="https://$host" --title="ARTEXSEO isolated WordPress" \
  --admin_user=fixture-admin --admin_email=fixture-admin@example.test --admin_password=fixture-only-admin --skip-email
id="$(wp user create fixture-pilot fixture-pilot@example.test --role=contributor --porcelain)"
test "$id" = 2
wp user add-cap "$id" upload_files
bridge_zip="${ARTEX_WP_FIXTURE_BRIDGE_ZIP:-}"
if [ -n "$bridge_zip" ]; then
  test -f "$bridge_zip"
  bridge_fixture_zip='/var/www/html/wp-content/artexseo-bridge-fixture.zip'
  docker cp "$bridge_zip" "$prefix-wp:$bridge_fixture_zip"
  check RC1_Install_Bridge_Artifact wp plugin install "$bridge_fixture_zip"
  docker exec "$prefix-wp" rm "$bridge_fixture_zip"
else
  docker cp integrations/wordpress/artexseo-bridge "$prefix-wp:/var/www/html/wp-content/plugins/"
fi
check PHP_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/artexseo-bridge.php
check PHP_admin_settings_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/admin.php
check PHP_pairing_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/onboarding.php
check PHP_seo_metadata_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-seo-metadata.php
check PHP_release_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release.php
check PHP_create_routes_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-create-routes.php
check PHP_managed_routes_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-managed.php
check PHP_managed_body_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-managed-body.php
check PHP_template_sources_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-template-sources.php
check PHP_template_probe_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-template-probe.php
check PHP_template_deploy_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-template-deploy.php
check PHP_block_template_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-block-template.php
check PHP_block_template_file_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-block-template-file.php
check PHP_block_template_source_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-block-template-source.php
check PHP_release_body_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-body.php
check PHP_media_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-media.php
check PHP_rich_body_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-rich-body.php
check PHP_release_effects_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/release-effects.php
wp plugin activate artexseo-bridge
wp rewrite structure '/%postname%/'
docker exec "$prefix-wp" sh -c 'printf "%s\n" "RewriteEngine On" "RewriteBase /" \
  "RewriteRule ^index\\.php$ - [L]" "RewriteCond %{REQUEST_FILENAME} !-f" \
  "RewriteCond %{REQUEST_FILENAME} !-d" "RewriteRule . /index.php [L]" > /var/www/html/.htaccess'
draft="$(wp post create --post_author=2 --post_status=draft --post_title='Fixture draft' --post_content=$'<!-- wp:paragraph -->\n<p>Keep this paragraph.</p>\n<!-- /wp:paragraph -->' --porcelain)"
media="$(wp post create --post_author=2 --post_type=attachment --post_status=inherit --post_mime_type=image/png --post_parent="$draft" --post_title='Fixture image' --porcelain)"
wp post meta add "$media" _wp_attachment_image_alt 'Original alternative text'
wp post meta add "$media" _wp_attached_file 'fixture.png'
target="$(wp post create --post_type=page --post_status=publish --post_title='Link target' --post_name=link-target --porcelain)"
other="$(wp post create --post_author=1 --post_status=draft --post_title='Other editor draft' --porcelain)"
(umask 077 && wp user application-password create fixture-pilot artex-r401 --porcelain > "$fixture/password")
(umask 077 && wp user application-password create fixture-pilot artex-r401-rotation --porcelain > "$fixture/rotation")
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=$host" \
  -addext "subjectAltName=DNS:$host" -keyout "$fixture/key.pem" -out "$fixture/cert.pem" >/dev/null 2>&1
node integrations/wordpress/test/tls-proxy.mjs "$fixture" "$wp_port" "$host" &
proxy_pid="$!"
for _ in {1..30}; do
  if [ -s "$fixture/port" ]; then break; fi
  sleep 1
done
port="$(cat "$fixture/port")"
curl --fail --silent --cacert "$fixture/cert.pem" --noproxy '*' --resolve "$host:$port:127.0.0.1" \
  "https://$host:$port/wp-json/?_fields=home" >/dev/null
export ARTEX_WP_FIXTURE_ADDR="127.0.0.1:$port"
export ARTEX_WP_FIXTURE_CERT="$fixture/cert.pem"
export ARTEX_WP_FIXTURE_PASSWORD="$fixture/password"
export ARTEX_WP_FIXTURE_ROTATION="$fixture/rotation"
export ARTEX_WP_FIXTURE_KEY="$key"
export ARTEX_WP_FIXTURE_DRAFT="$draft"
export ARTEX_WP_FIXTURE_MEDIA="$media"
export ARTEX_WP_FIXTURE_TARGET="$target"
export ARTEX_WP_FIXTURE_OTHER="$other"
ARTEX_WP_FIXTURE_ID="$(wp option get artexseo_bridge_identity)"
export ARTEX_WP_FIXTURE_ID
wp core version
docker exec "$prefix-db" mariadb --version
docker exec "$prefix-wp" php -r 'echo PHP_VERSION . "\n";'
test "$(wp core version)" = "7.1.5"
if [ "$#" -ne 0 ]; then
  "$@"
  exit
fi

prepare_release_fixture() {
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nprefix=%q\nwp_cli_image=%q\n' "$prefix" "$wp_cli_image"
    declare -f wp
    printf 'wp "$@"\n'
  } > "$fixture/wp-cli"
  chmod 700 "$fixture/wp-cli"
  export ARTEX_WP_FIXTURE_RELEASE_CLI="$fixture/wp-cli"
  wp role create artexseo-release 'ARTEXSEO Release Fixture'
  wp cap add artexseo-release read edit_posts artexseo_release_posts artexseo_update_published_posts
  release_user="$(wp user create fixture-release fixture-release@example.test --role=artexseo-release --porcelain)"
  (set -o noclobber; umask 077; wp user application-password create fixture-release artex-r504 --porcelain > "$fixture/release-password")
  (set -o noclobber; umask 077; wp user application-password create fixture-admin artex-r504-manual-edit --porcelain > "$fixture/release-admin")
  export ARTEX_WP_FIXTURE_RELEASE_PASSWORD="$fixture/release-password"
  export ARTEX_WP_FIXTURE_RELEASE_ADMIN="$fixture/release-admin"
}

prepare_block_template_preview() {
  docker exec "$prefix-wp" mkdir -p /var/www/html/wp-content/mu-plugins
  docker cp integrations/wordpress/test/block-template-preview.php "$prefix-wp:/var/www/html/wp-content/mu-plugins/artex-block-preview.php"
  check PHP_block_template_preview_fixture docker exec --user 33:33 "$prefix-wp" php -l /var/www/html/wp-content/mu-plugins/artex-block-preview.php
  wp cap add artexseo-release artexseo_discover_templates artexseo_deploy_block_templates
}

install_release_test_plugin() {
  local package="$1" digest="$2"
  local zip="$fixture/$package.zip" remote="/var/www/html/wp-content/$package.zip"
  curl --fail --silent --show-error --location --retry 3 --retry-all-errors --max-time 40 \
    "https://downloads.wordpress.org/plugin/$package.zip" --output "$zip" || return
  test "$(openssl dgst -sha256 -r "$zip" | cut -d ' ' -f1)" = "$digest" || return 1
  docker cp "$zip" "$prefix-wp:$remote" || return
  wp plugin install "$remote" --activate || return
  docker exec "$prefix-wp" rm "$remote"
}
prepare_release_plugins() {
  docker run -d --name "$prefix-redis" --network "$prefix" "$redis_image" >/dev/null
  for _ in {1..10}; do
    if docker exec "$prefix-redis" redis-cli ping > /dev/null 2>&1; then break; fi
    sleep 1
  done
  docker exec "$prefix-redis" redis-cli ping
  check Yoast_plugin install_release_test_plugin wordpress-seo.28.9 1f1af9d3dff70288b37e6edc04e27cff4979b258f62960c0b91c092614bf2301
  check Redis_Object_Cache_plugin install_release_test_plugin redis-cache.3.0.2 89dc9553b5014d2f752b8cc6d945a5117974eb92225f6cfe15618b7f275ec31f
  check Enable_persistent_object_cache wp redis enable
  check Verify_persistent_object_cache wp eval 'if (!wp_using_ext_object_cache()) { WP_CLI::error("Missing cache drop-in"); }
  if (!wp_cache_set("persistent", "fixture", "artex-r601")) { WP_CLI::error("Redis write failed"); }'
  check Read_persistent_object_cache wp eval 'if (wp_cache_get("persistent", "artex-r601") !== "fixture") { WP_CLI::error("Redis cache did not survive a request"); }'
}

case "$fixture_mode" in
  rc1)
    prepare_release_plugins
    prepare_release_fixture
    # shellcheck source=integrations/wordpress/test/seo-metadata.sh
    source integrations/wordpress/test/seo-metadata.sh
    exit
    ;;
  classic-batches)
    prepare_release_fixture
    source integrations/wordpress/test/theme-artifact-fixture.sh
    exit
    ;;
  large-template)
    prepare_release_fixture
    prepare_block_template_preview
    source integrations/wordpress/test/block-template-runtime.sh
    exit
    ;;
esac

# The legacy fixture verifies read and deny-only behavior through real REST.
# shellcheck source=integrations/wordpress/test/legacy-rest.sh
source integrations/wordpress/test/legacy-rest.sh
verify_legacy_rest

export ARTEX_WP_FIXTURE_COMMAND="$fixture/command.json"
export ARTEX_WP_FIXTURE_REQUIRED=1
export ARTEX_TEST_REQUIRE_POSTGRES=1
if go test -json -race -p 1 -count=1 ./db ./internal/wordpress ./server -run '^TestWordPress' -skip '^TestWordPress(ThemeArtifactLifecycle|NativeBlockSharedRuntime|TemplateResponsivePublicProof|Template(Directory|Batch|LargeBatch)Runtime|RC1SEO|R504|R603(Media|ImageWorkflow)|R604(CreateRoutes|TopicWorkflow|Managed(Bridge|Workflow)|TemplateSources|ElementorDeployment))$' > "$fixture/go-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/go-tests.json" "$results" "$go_result"
check V1_Schema python3 integrations/wordpress/test/schema.py --schema v1
check V2_Schema python3 integrations/wordpress/test/schema.py --schema v2
check V2_generated_request python3 integrations/wordpress/test/schema.py --schema v2 "$ARTEX_WP_FIXTURE_COMMAND"

# V3 uses a separate dedicated fixture account after the historical contract run.
prepare_release_plugins
docker exec "$prefix-wp" mkdir -p /var/www/html/wp-content/mu-plugins
docker cp integrations/wordpress/test/release-observer.php "$prefix-wp:/var/www/html/wp-content/mu-plugins/"
check PHP_release_observer_syntax docker exec "$prefix-wp" php -l /var/www/html/wp-content/mu-plugins/release-observer.php
install_german_core_translations() {
  local catalog="$fixture/de_DE.mo"
  # The official 7.1.5 archive is overwritten during translation updates.
  # Use its verified 2026-11-29 catalog for native typography regressions.
  # Source: https://downloads.wordpress.org/translation/core/7.1.5/de_DE.zip
  gzip -dc integrations/wordpress/test/de_DE-7.1.5.mo.gz > "$catalog" || return
  test "$(openssl dgst -sha256 -r "$catalog" | cut -d ' ' -f1)" = \
    '63f6f39697657fa69d7e8232414139553d277e851d470f3f52dff4723234657d' || return
  docker exec "$prefix-wp" mkdir -p /var/www/html/wp-content/languages || return
  docker cp "$catalog" "$prefix-wp:/var/www/html/wp-content/languages/" || return
  wp eval 'wp_cache_delete(md5(WP_LANG_DIR . "/"), "translation_files");
if (!in_array("de_DE", get_available_languages(), true)) { WP_CLI::error("Missing German translations"); }'
}
check German_core_translations install_german_core_translations
prepare_release_fixture
# shellcheck source=integrations/wordpress/test/seo-metadata.sh
source integrations/wordpress/test/seo-metadata.sh
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_PATHS', array('/r504-release/', '/r504-workflow/', '/r601-revoked/',
    '/guides/how-to/r602-release/', '/guides/how-to/r602-draft/',
    '/r621-recapture/', '/r621-source-drift/', '/r621-structured/', '/r621-legacy/'));
define('ARTEXSEO_BRIDGE_RELEASE_RESTORE', true);"
export ARTEX_WP_FIXTURE_RELEASE_COMMAND="$fixture/release-command.json"
export ARTEX_WP_FIXTURE_BODY_COMMAND="$fixture/body-command.json"
export ARTEX_WP_FIXTURE_RELEASE_REQUIRED=1
if go test -json -race -p 1 -count=1 ./server -run '^TestWordPressR504$' > "$fixture/release-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/release-tests.json" "$results" "$go_result" v3
check V3_Schema python3 integrations/wordpress/test/schema.py --schema v3
check V3_generated_request python3 integrations/wordpress/test/schema.py --schema v3 "$ARTEX_WP_FIXTURE_RELEASE_COMMAND"
check V3_structured_body_request python3 integrations/wordpress/test/schema.py --schema v3 "$ARTEX_WP_FIXTURE_BODY_COMMAND"

# Enroll the media extension after exercising all legacy V3 capabilities.
wp cap add artexseo-release artexseo_import_media
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_PATHS', array('/r603-media/', '/r603-shared-zero/', '/r603-shared-one/', '/r603-shared-multi/'));
define('ARTEXSEO_BRIDGE_CREATE_RULES', array(
    array('prefix' => '/', 'slug_prefix' => 'r604-topic'),
    array('prefix' => '/guides/', 'slug_prefix' => 'r604-topic')
));
define('ARTEXSEO_BRIDGE_RELEASE_RESTORE', true);
define('ARTEXSEO_BRIDGE_MEDIA_ENABLED', true);"
export ARTEX_WP_FIXTURE_MEDIA_REQUIRED=1
export ARTEX_WP_FIXTURE_MEDIA_COMMAND="$fixture/media-command.json"
export ARTEX_WP_FIXTURE_RICH_COMMAND="$fixture/rich-command.json"
if go test -json -race -p 1 -count=1 ./server -run '^TestWordPress(R603(Media|ImageWorkflow)|R604(CreateRoutes|TopicWorkflow))$' > "$fixture/media-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/media-tests.json" "$results" "$go_result" v3-media
check V3_media_generated_request python3 integrations/wordpress/test/schema.py --schema media "$ARTEX_WP_FIXTURE_MEDIA_COMMAND"
check V3_media_article_request python3 integrations/wordpress/test/schema.py --schema v3-media "$ARTEX_WP_FIXTURE_RICH_COMMAND"

wp rewrite structure '/articles/%postname%/'
wp cap add artexseo-release artexseo_inventory_pages artexseo_update_managed_objects
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_RESTORE', true);
define('ARTEXSEO_BRIDGE_INVENTORY_ENABLED', true);
define('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES', array(
    array('object_type' => 'post', 'prefix' => '/articles/', 'fields' => array('content')),
    array('object_type' => 'page', 'prefix' => '/services/', 'fields' => array('title', 'content')),
    array('object_type' => 'page', 'prefix' => '/', 'fields' => array('content')),
    array('object_type' => 'page', 'prefix' => '/', 'fields' => array('content'), 'static_home' => true)
));"
export ARTEX_WP_FIXTURE_MANAGED_REQUIRED=1
export ARTEX_WP_FIXTURE_MANAGED_COMMAND="$fixture/managed-command.json"
if go test -json -race -p 1 -count=1 ./internal/wordpress ./server -run '^TestWordPressR604Managed(Bridge|Workflow)$' > "$fixture/managed-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/managed-tests.json" "$results" "$go_result" v3-managed
check V3_managed_article_request python3 integrations/wordpress/test/schema.py --schema v3-managed "$ARTEX_WP_FIXTURE_MANAGED_COMMAND"
source integrations/wordpress/test/theme-artifact-fixture.sh

# shellcheck source=integrations/wordpress/test/template-sources.sh
source integrations/wordpress/test/template-sources.sh

# Count persisted Bridge mutations by protocol. Idempotent requests and the
# seeded V1 historical receipt do not contribute to this acceptance total.
# shellcheck disable=SC2016
wp eval '
global $wpdb;
$table = artexseo_bridge_table();
$counts = array("v2_transactions" => 0, "v2_actions" => 0, "v3_drafts" => 0, "v3_releases" => 0, "v3_managed_releases" => 0,
    "v3_imported_assets" => 0, "v3_block_template_deployments" => 0, "v3_shared_block_template_deployments" => 0,
    "v3_elementor_deployments" => 0);
foreach ($wpdb->get_col("SELECT result FROM $table WHERE result<>\"\"") as $raw) {
    $receipt = json_decode($raw, true, 24, JSON_THROW_ON_ERROR);
    switch ($receipt["contract_version"] ?? "") {
        case "WordPressWrite@2":
            $counts["v2_transactions"]++;
            $counts["v2_actions"] += count($receipt["actions"]);
            break;
        case "WordPressDraft@1":
        case "WordPressDraft@2":
            $counts["v3_drafts"]++;
            break;
        case "WordPressPublish@1":
        case "WordPressPublish@2":
            $counts["v3_releases"]++;
            break;
        case "WordPressPublish@3":
            $counts["v3_managed_releases"]++;
            break;
        case "WordPressMedia@1":
            if ($receipt["state"] === "complete") {
                $counts["v3_imported_assets"]++;
            }
            break;
        case "WordPressTemplateDeployment@1":
            if ($receipt["adapter"] === "block_theme") {
                $key = ($receipt["theme"] ?? "") === "artex-runtime-block"
                    ? "v3_shared_block_template_deployments" : "v3_block_template_deployments";
                $counts[$key]++;
            }
            if ($receipt["adapter"] === "elementor_document") { $counts["v3_elementor_deployments"]++; }
            break;
    }
}
if ($wpdb->last_error || min(array_diff_key($counts, array("v3_elementor_deployments" => 0, "v3_shared_block_template_deployments" => 0))) < 1 ||
    $counts["v3_block_template_deployments"] !== 11 || $counts["v3_shared_block_template_deployments"] !== '"$shared_block_runtime_expected"') {
    WP_CLI::error("Missing isolated write evidence");
}
WP_CLI::log("Isolated WordPress writes: " . wp_json_encode($counts));
'

if [ "${ARTEX_WP_FIXTURE_REQUIRE_BROWSER:-0}" = 1 ] || node -e 'require.resolve("playwright")' >/dev/null 2>&1; then
  check Elementor_isolated_suite bash integrations/wordpress/test/elementor-isolated.sh
else
  record SKIPPED Elementor_isolated_suite
  printf '%s\n' 'Elementor checks: PASS=0 FAIL=0 SKIPPED=1'
fi
