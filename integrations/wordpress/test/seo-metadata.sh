#!/usr/bin/env bash
# Run within isolated.sh before other V3 fixtures rewrite the Bridge policy.
rc1_theme="$(wp option get stylesheet)"
rc1_theme_dir='/var/www/html/wp-content/themes/artexseo-native-metadata'
docker exec "$prefix-wp" mkdir -p "$rc1_theme_dir"
docker exec -i "$prefix-wp" sh -c 'cat > "$1/style.css"' sh "$rc1_theme_dir" <<'CSS'
/*
Theme Name: ARTEXSEO Native Metadata Fixture
Version: 1.0
*/
CSS
docker exec -i "$prefix-wp" sh -c 'cat > "$1/functions.php"' sh "$rc1_theme_dir" <<'PHP'
<?php
add_action('after_setup_theme', static function (): void {
    add_theme_support('title-tag');
    add_theme_support('post-thumbnails');
});
PHP
docker exec -i "$prefix-wp" sh -c 'cat > "$1/header.php"' sh "$rc1_theme_dir" <<'PHP'
<!doctype html>
<html <?php language_attributes(); ?>>
<head>
<meta charset="<?php bloginfo('charset'); ?>">
<meta name="viewport" content="width=device-width, initial-scale=1">
<?php wp_head(); ?>
</head>
<body <?php body_class(); ?>>
<?php wp_body_open(); ?>
PHP
docker exec -i "$prefix-wp" sh -c 'cat > "$1/footer.php"' sh "$rc1_theme_dir" <<'PHP'
<?php wp_footer(); ?>
</body>
</html>
PHP
docker exec -i "$prefix-wp" sh -c 'cat > "$1/index.php"' sh "$rc1_theme_dir" <<'PHP'
<?php get_header(); ?>
<main>
<?php while (have_posts()) : the_post(); ?>
<article <?php post_class(); ?>>
<h1><?php the_title(); ?></h1>
<?php the_post_thumbnail(); ?>
<div class="entry-content"><?php the_content(); ?></div>
</article>
<?php endwhile; ?>
</main>
<?php get_footer(); ?>
PHP
check RC1_SEO_activate_title_tag_theme wp theme activate artexseo-native-metadata
check RC1_SEO_enable_release_scope wp cap add artexseo-release artexseo_import_media artexseo_inventory_pages artexseo_update_managed_objects
set_bridge_config "define('ARTEXSEO_BRIDGE_SITE_ID', 'wp-fixture');
define('ARTEXSEO_PILOT_USER_ID', $release_user);
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_RESTORE', true);
define('ARTEXSEO_BRIDGE_SEO_METADATA_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_PATHS', array('/rc1-seo-draft/', '/rc1-seo-new/', '/rc1-seo-recapture/'));
define('ARTEXSEO_BRIDGE_MEDIA_ENABLED', true);
define('ARTEXSEO_BRIDGE_INVENTORY_ENABLED', true);
define('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES', array(array('object_type' => 'page', 'prefix' => '/', 'fields' => array('content', 'title'))));"
check RC1_SEO_metadata_conflicting_plugin python3 integrations/wordpress/test/seo-metadata.py conflict
check RC1_SEO_native_switch wp plugin deactivate wordpress-seo
ARTEX_WP_FIXTURE_SEO_PAGE="$(wp post create --post_type=page --post_status=publish --post_title='原生页面标题' \
  --post_name=rc1-seo-managed --post_author=1 --post_content=$'<!-- wp:paragraph -->\n<p>保留页面正文。</p>\n<!-- /wp:paragraph -->' --porcelain)"
export ARTEX_WP_FIXTURE_SEO_PAGE
export ARTEX_WP_FIXTURE_RC1_COMMAND="$fixture/rc1-seo-command.json"
check RC1_SEO_metadata_CAS_and_public_readback python3 integrations/wordpress/test/seo-metadata.py native
check RC1_SEO_Schema python3 integrations/wordpress/test/schema.py --schema v4-seo "$ARTEX_WP_FIXTURE_RC1_COMMAND"
export ARTEX_WP_FIXTURE_RC1_REQUIRED=1
if go test -json -race -p 1 -count=1 ./server -run '^TestWordPressRC1SEO$' > "$fixture/rc1-seo-tests.json"; then
  go_result=0
else
  go_result=$?
fi
python3 integrations/wordpress/test/go-results.py "$fixture/rc1-seo-tests.json" "$results" "$go_result" rc1-seo
check RC1_SEO_restore_Yoast_fixture wp plugin activate wordpress-seo
check RC1_SEO_no_duplicate_plugin_output python3 integrations/wordpress/test/seo-metadata.py conflict after-native
check RC1_SEO_restore_active_theme wp theme activate "$rc1_theme"
check RC1_SEO_restore_release_caps wp cap remove artexseo-release artexseo_import_media artexseo_inventory_pages artexseo_update_managed_objects
