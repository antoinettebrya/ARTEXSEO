#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
node -e 'require.resolve("playwright")'

runtime_dir="$(mktemp -d "${RUNNER_TEMP:-/tmp}/artex-elementor-runtime.XXXXXX")"
export ARTEX_WP_ELEMENTOR_RUNTIME_DIR="$runtime_dir"
export ARTEX_TEST_REQUIRE_POSTGRES=1 ARTEX_WP_FIXTURE_REQUIRED=1
pg=""
preview_pid=""
finish() {
  local status=$?
  trap - EXIT
  touch "$runtime_dir/finished"
  if [ -n "$preview_pid" ]; then
    if ! wait "$preview_pid"; then status=1; fi
  fi
  if [ "$status" -ne 0 ]; then
    for log in preview renderer; do
      if [ -f "$runtime_dir/$log.log" ]; then tail -60 "$runtime_dir/$log.log" >&2; fi
    done
  fi
  if [ -n "$pg" ]; then docker stop "$pg" >/dev/null 2>&1 || true; fi
  rm -rf -- "$runtime_dir"
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [ -z "${ARTEX_PG_DSN:-}" ]; then
  pg="$(basename "$runtime_dir")-pg"
  readonly postgres_image='postgres:16.16-alpine@sha256:f2f98726820d0342055351c6e9d36e705f5bfffb3dd53ff556325114b08afb6d'
  docker run -d --rm --name "$pg" -e POSTGRES_PASSWORD=fixture-only -e POSTGRES_DB=artexelementor \
    -p 127.0.0.1::5432 "$postgres_image" >/dev/null
  for _ in {1..45}; do
    if docker exec "$pg" pg_isready -U postgres -d artexelementor >/dev/null 2>&1; then break; fi
    sleep 1
  done
  docker exec "$pg" pg_isready -U postgres -d artexelementor >/dev/null
  ARTEX_PG_DSN="postgres://postgres:fixture-only@$(docker port "$pg" 5432/tcp)/artexelementor?sslmode=disable"
  export ARTEX_PG_DSN
fi

# Separate WordPress, MariaDB, TLS proxies and volumes share a fixture host
# name so the same canonical native identity can be verified before publishing.
bash integrations/wordpress/test/isolated.sh bash integrations/wordpress/test/elementor-isolated.sh --inside --runtime-preview \
  > "$runtime_dir/preview.log" 2>&1 &
preview_pid=$!
bash integrations/wordpress/test/isolated.sh bash integrations/wordpress/test/elementor-isolated.sh --inside --runtime-target
