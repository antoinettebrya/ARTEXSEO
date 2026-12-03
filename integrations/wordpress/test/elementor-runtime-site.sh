# shellcheck shell=bash
runtime_dir="${ARTEX_WP_ELEMENTOR_RUNTIME_DIR:?Requires elementor-runtime.sh}"
theme="$fixture/artex-elementor-runtime"
mkdir -p "$theme"
cat > "$theme/style.css" <<'CSS'
/*
Theme Name: ARTEXSEO Elementor Runtime Fixture
Version: 1.0
*/
CSS
cat > "$theme/index.php" <<'PHP'
<!doctype html>
<html <?php language_attributes(); ?>>
<head><meta charset="<?php bloginfo('charset'); ?>"><meta name="viewport" content="width=device-width,initial-scale=1">
<title><?php echo esc_html(wp_get_document_title()); ?></title><?php wp_head(); ?></head>
<body <?php body_class(); ?>><?php wp_body_open(); ?>
<main id="main" class="entry-content">
<?php while (have_posts()) { the_post(); the_content(); } ?>
</main>
<?php wp_footer(); ?></body></html>
PHP
docker cp "$theme" "$prefix-wp:/var/www/html/wp-content/themes/artex-elementor-runtime"
check_elementor Elementor_runtime_theme wp theme activate artex-elementor-runtime
export ARTEX_WP_ELEMENTOR_OBJECT="$object"
renderer="$(pwd)/integrations/wordpress/test/elementor-runtime-render.cjs"
if [ "$2" = --runtime-preview ]; then
  {
    printf '%s\n' '#!/bin/bash' 'set -euo pipefail'
    printf 'export PATH=%q\n' "$PATH"
    printf 'prefix=%q wp_cli_image=%q\n' "$prefix" "$wp_cli_image"
    declare -f wp
    printf '%s\n' 'wp "$@"'
  } > "$runtime_dir/preview-wp-cli"
  chmod 0700 "$runtime_dir/preview-wp-cli"
  {
    printf '%s\n' '#!/bin/bash' 'set -euo pipefail'
    printf 'export ARTEX_WP_FIXTURE_ADDR=%q ARTEX_WP_ELEMENTOR_OBJECT=%q ARTEX_WP_ELEMENTOR_CLI=%q\n' \
      "$ARTEX_WP_FIXTURE_ADDR" "$object" "$runtime_dir/preview-wp-cli"
    printf 'export ARTEX_WP_CHROMIUM=%q NODE_PATH=%q HOME=%q\n' "${ARTEX_WP_CHROMIUM:-}" "${NODE_PATH:-}" "$HOME"
    printf 'exec %q %q preview 2>>%q\n' "$(command -v node)" "$renderer" "$runtime_dir/renderer.log"
  } > "$runtime_dir/preview.tmp"
  chmod 0700 "$runtime_dir/preview.tmp"
  mv "$runtime_dir/preview.tmp" "$runtime_dir/preview"
  for _ in {1..600}; do
    if [ -e "$runtime_dir/finished" ]; then exit 0; fi
    sleep 1
  done
  exit 1
fi

for _ in {1..90}; do
  if [ -x "$runtime_dir/preview" ]; then break; fi
  sleep 1
done
test -x "$runtime_dir/preview"
check_elementor Elementor_runtime_baseline node "$renderer" baseline
{
  printf '%s\n' '#!/bin/bash' 'set -euo pipefail'
  printf 'export PATH=%q\n' "$PATH"
  printf 'prefix=%q wp_cli_image=%q\n' "$prefix" "$wp_cli_image"
  declare -f wp
  printf '%s\n' 'wp "$@"'
} > "$runtime_dir/target-wp-cli"
chmod 0700 "$runtime_dir/target-wp-cli"
run_elementor_shared_runtime() {
  local status=0 report_status=0
  go test -json -race -p 1 ./server -run '^TestSEOElementorSharedRecovery$' -count=1 \
    > "$runtime_dir/target-go.json" || status=$?
  python3 integrations/wordpress/test/go-results.py "$runtime_dir/target-go.json" "$runtime_dir/target-go-results" "$status" elementor-runtime || report_status=$?
  skipped="$(awk '$1 == "SKIPPED" { count++ } END { print count+0 }' "$runtime_dir/target-go-results")" || return 1
  return "$report_status"
}
check_elementor Elementor_shared_automatic_restore run_elementor_shared_runtime
check_elementor Elementor_runtime_public_fault test "$(wp option get artexseo_fixture_elementor_runtime_public_fault)" = 1
check_elementor Elementor_runtime_one_apply_one_restore native_save_count 2
check_elementor Elementor_runtime_preflight_zero_saves test "$(wp option get artexseo_fixture_elementor_preflight_saved_count)" = 0
check_elementor Elementor_runtime_restored_editor_and_public node "$renderer" restored
