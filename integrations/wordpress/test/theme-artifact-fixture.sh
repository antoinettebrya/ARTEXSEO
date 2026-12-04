#!/usr/bin/env bash
# Sourced by isolated.sh after the WordPress CLI and HTTPS fixture are available.

wp cap add artexseo-release artexseo_discover_templates
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_PATHS', array('/artex-theme-article/'));"

# Both the writer and the PHP reader use the same native Docker filesystem.
# Cross-kernel desktop file sharing does not provide coherent symlink renames.
classic_worker_arch="$(docker image inspect "$wp_image" --format '{{.Architecture}}')"
worker_artifact="${ARTEX_WP_FIXTURE_THEME_WORKER:-}"
if [[ -z "$worker_artifact" ]]; then
  worker_artifact="$fixture/artexseo-theme-worker"
  CGO_ENABLED=0 GOOS=linux GOARCH="$classic_worker_arch" go build -o "$worker_artifact" ./cmd/artexseo-theme-worker
fi
test -x "$worker_artifact"
docker run -d --name "$prefix-theme-worker" --network "$prefix" -p 127.0.0.1::9443 -p 127.0.0.1::9444 \
  -v "$prefix-theme-store:/artex-theme-store:rw" --entrypoint /bin/sh "$wp_image" -c 'exec tail -f /dev/null' >/dev/null
docker cp "$worker_artifact" "$prefix-theme-worker:/usr/local/bin/artexseo-theme-worker"
docker exec "$prefix-theme-worker" mkdir -m 0700 -p /run/artex-fixture
{
  printf '#!/usr/bin/env bash\nset -euo pipefail\n'
  printf 'worker=%q\nstaging=%q\n' "$prefix-theme-worker" "$fixture/theme-store"
  cat <<'SH'
case "$1" in
  initialize)
    docker exec "$worker" mkdir -p /artex-theme-store/active /artex-theme-store/original
    docker cp "$staging/original/." "$worker:/artex-theme-store/original"
    docker cp "$staging/worker.json" "$worker:/run/artex-fixture/config.json"
    docker cp "$staging/key" "$worker:/run/artex-fixture/key"
    docker exec "$worker" chmod 600 /run/artex-fixture/key
    docker exec "$worker" artexseo-theme-worker -config /run/artex-fixture/config.json -initialize-from /artex-theme-store/original
    docker exec -d "$worker" artexseo-theme-worker -config /run/artex-fixture/config.json
    for _ in {1..30}; do
      if docker exec "$worker" test -S /run/artex-fixture/worker.sock; then exit; fi
      sleep 0.1
    done
    exit 1
    ;;
  remote)
    case "${2:-}" in 9443|9444) port="$2" ;; *) exit 64 ;; esac
    remote="/run/artex-fixture/remote-$port"
    docker exec "$worker" mkdir -m 0700 -p "$remote"
    docker cp "$staging/remote-$port/." "$worker:$remote"
    docker exec "$worker" chmod 600 "$remote/signing-key" "$remote/server-key.pem"
    docker exec -d "$worker" artexseo-theme-worker -config "$remote/worker.json"
    docker port "$worker" "$port/tcp"
    ;;
  preview)
    docker exec "$worker" mkdir -p /artex-theme-store/preview
    docker cp "$staging/preview/." "$worker:/artex-theme-store/preview"
    ;;
  request)
    docker exec -i "$worker" php -r '
      $payload = stream_get_contents(STDIN);
      $socket = stream_socket_client("unix:///run/artex-fixture/worker.sock");
      if (!$socket) { exit(1); }
      stream_set_timeout($socket, 10);
      $request = "POST /theme-control HTTP/1.1\r\nHost: theme-control.internal\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " . strlen($payload) . "\r\n\r\n" . $payload;
      $input = fopen("php://memory", "r+");
      fwrite($input, $request);
      rewind($input);
      stream_copy_to_stream($input, $socket);
      echo stream_get_contents($socket);
    '
    ;;
  *) exit 64 ;;
esac
SH
} > "$fixture/theme-driver"
chmod 700 "$fixture/theme-driver"

docker exec "$prefix-wp" mkdir -p /var/www/html/wp-content/mu-plugins/artifact-loader
docker cp integrations/wordpress/test/theme-artifact-probe.php \
  "$prefix-wp:/var/www/html/wp-content/mu-plugins/artex-theme-artifact-fixture.php"
docker cp "${ARTEX_WP_FIXTURE_THEME_LOADER:-integrations/wordpress/artexseo-theme-artifact-loader.php}" \
  "$prefix-wp:/var/www/html/wp-content/mu-plugins/artifact-loader/theme-loader.php"
docker exec -i "$prefix-wp" sh -c 'cat > /var/www/html/wp-content/mu-plugins/artex-theme-loader-fixture.php' <<'PHP'
<?php
if (wp_get_environment_type() === 'local') {
    define('ARTEXSEO_THEME_ARTIFACT_ROOT', '/artex-theme-store/active');
    define('ARTEXSEO_THEME_ARTIFACT_STYLESHEET', 'artex-managed');
    require WPMU_PLUGIN_DIR . '/artifact-loader/theme-loader.php';
}
PHP
check PHP_theme_artifact_loader docker exec "$prefix-wp" php -l /var/www/html/wp-content/mu-plugins/artifact-loader/theme-loader.php
docker exec "$prefix-wp" ln -s /artex-theme-store/active/current /var/www/html/wp-content/themes/artex-managed
docker exec "$prefix-wp" ln -s /artex-theme-store/preview /var/www/html/wp-content/themes/artex-preview
docker cp integrations/wordpress/theme-artifact-check.php "$prefix-wp:/tmp/artex-theme-artifact-check.php"
{
  printf '#!/usr/bin/env bash\nset -euo pipefail\n'
  printf 'if [ "${1:-}" = display ]; then exec docker exec %q php /tmp/artex-theme-artifact-check.php /artex-theme-store/preview/index.php; fi\n' "$prefix-wp"
  printf 'docker exec %q php -l /artex-theme-store/preview/index.php\n' "$prefix-wp"
} > "$fixture/theme-lint"
chmod 700 "$fixture/theme-lint"
export ARTEX_WP_FIXTURE_ARTIFACT_REQUIRED=1
export ARTEX_WP_FIXTURE_ARTIFACT_ROOT="$fixture/theme-store"
export ARTEX_WP_FIXTURE_ARTIFACT_LINT="$fixture/theme-lint"
export ARTEX_WP_FIXTURE_ARTIFACT_DRIVER="$fixture/theme-driver"
classic_batch_cases='^(SharedRuntimeLargeImpactUnixSocket|SharedRuntimeLargeImpactRemoteNodes|SharedRuntimeSingleRemoteWorker)$'
classic_artifact_result=theme-artifact
classic_artifact_filter=(-run '^TestWordPressThemeArtifactLifecycle$' -skip "^TestWordPressThemeArtifactLifecycle$/${classic_batch_cases}")
if [ "${ARTEX_WP_FIXTURE_MODE:-}" = classic-batches ]; then
  classic_artifact_result=theme-artifact-batches
  classic_artifact_filter=(-timeout 56m -run "^TestWordPressThemeArtifactLifecycle$/${classic_batch_cases}")
fi
if go test -json -race -p 1 -count=1 ./server "${classic_artifact_filter[@]}" > "$fixture/theme-artifact-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/theme-artifact-tests.json" "$results" "$go_result" "$classic_artifact_result"
