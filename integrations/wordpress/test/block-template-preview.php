<?php

defined('ABSPATH') || exit;

if (wp_get_environment_type() !== 'local' ||
    ($_SERVER['HTTP_X_ARTEX_FIXTURE_BLOCK_PREVIEW'] ?? '') !== 'isolated-block-preview') {
    return;
}

add_filter('pre_option_stylesheet', static fn(): string => 'artex-block-preview');
add_filter('pre_option_template', static fn(): string => 'artex-block-preview');
add_action('wp_before_include_template', static function (): void {
    global $_wp_current_template_id;
    header('X-Artex-Fixture-Block-Source: ' . $_wp_current_template_id);
});
