#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
fixture="$(mktemp -d "${RUNNER_TEMP:-/tmp}/artex-r401.XXXXXX")"
prefix="artex-$(basename "$fixture" | tr '[:upper:]' '[:lower:]')"
host="wp.r4.test"
proxy_pid=""
cleanup() {
  if [ -n "$proxy_pid" ]; then kill "$proxy_pid" 2>/dev/null || true; fi
  docker rm -fv "$prefix-wp" "$prefix-db" >/dev/null 2>&1 || true
  docker network rm "$prefix" >/dev/null 2>&1 || true
  rm -rf -- "$fixture"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
key="$(openssl rand -base64 32)"
docker network create "$prefix" >/dev/null
docker run -d --name "$prefix-db" --network "$prefix" \
  -e MARIADB_ROOT_PASSWORD=fixture-mariadb -e MARIADB_DATABASE=wordpress \
  -e MARIADB_USER=wordpress -e MARIADB_PASSWORD=fixture-db mariadb:11.4 >/dev/null
for _ in {1..45}; do
  if docker exec "$prefix-db" healthcheck.sh --connect --innodb_initialized >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$prefix-db" healthcheck.sh --connect --innodb_initialized
docker run -d --name "$prefix-wp" --network "$prefix" -p 127.0.0.1::80 \
  -e WORDPRESS_DB_HOST="$prefix-db" -e WORDPRESS_DB_USER=wordpress -e WORDPRESS_DB_PASSWORD=fixture-db \
  -e WORDPRESS_DB_NAME=wordpress -e WORDPRESS_DB_CHARSET=utf8mb4 \
  -e "WORDPRESS_CONFIG_EXTRA=define('ARTEXSEO_PILOT_USER_ID', 2);
define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_BRIDGE_KEY', '$key');
define('WP_HOME', 'https://$host');
define('WP_SITEURL', 'https://$host');
define('WP_ENVIRONMENT_TYPE', 'local');
define('WP_HTTP_BLOCK_EXTERNAL', true);
define('DISABLE_WP_CRON', true);
if ((\$_SERVER['HTTP_X_FORWARDED_PROTO'] ?? '') === 'https') { \$_SERVER['HTTPS'] = 'on'; }" \
  wordpress:php8.3-apache >/dev/null
wp_port="$(docker port "$prefix-wp" 80)"
wp_port="${wp_port##*:}"
for _ in {1..45}; do
  if curl -sS --max-time 2 -o /dev/null "http://127.0.0.1:$wp_port/wp-includes/version.php" 2>/dev/null; then break; fi
  sleep 1
done
wp() {
  docker run --rm --network "$prefix" --user 33:33 --volumes-from "$prefix-wp" \
    -e WORDPRESS_DB_HOST="$prefix-db" -e WORDPRESS_DB_USER=wordpress \
    -e WORDPRESS_DB_PASSWORD=fixture-db -e WORDPRESS_DB_NAME=wordpress wordpress:cli-php8.3 wp "$@"
}
wp core install --url="https://$host" --title="ARTEXSEO isolated WordPress" \
  --admin_user=fixture-admin --admin_email=fixture-admin@example.test --admin_password=fixture-only-admin --skip-email
id="$(wp user create fixture-pilot fixture-pilot@example.test --role=contributor --porcelain)"
test "$id" = 2
wp user add-cap "$id" upload_files
docker cp integrations/wordpress/artexseo-bridge "$prefix-wp:/var/www/html/wp-content/plugins/"
docker exec "$prefix-wp" php -l /var/www/html/wp-content/plugins/artexseo-bridge/artexseo-bridge.php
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
export ARTEX_WP_FIXTURE_ID="$(wp option get artexseo_bridge_identity)"
wp core version
docker exec "$prefix-db" mariadb --version
docker exec "$prefix-wp" php -r 'echo PHP_VERSION . "\n";'
if [ "$#" -eq 0 ]; then
  export ARTEX_WP_FIXTURE_COMMAND="$fixture/command.json"
  set -- go test -race -v ./server -run '^TestWordPressR401$' -count=1
fi
"$@"

if [ -n "${ARTEX_WP_FIXTURE_COMMAND:-}" ]; then
  python3 integrations/wordpress/test/schema.py "$ARTEX_WP_FIXTURE_COMMAND"
fi
