<?php

defined('ABSPATH') || exit;

if (wp_get_environment_type() !== 'local') {
    return;
}

$preview = match ($_SERVER['HTTP_X_ARTEX_FIXTURE_BLOCK_PREVIEW'] ?? '') {
    'isolated-block-preview' => 'artex-block-preview',
    'isolated-runtime-preview' => 'artex-block-runtime-preview',
    'isolated-directory-preview' => 'artex-directory-preview',
    default => '',
};
if ($preview === '') {
    return;
}
add_filter('pre_option_stylesheet', static fn(): string => $preview);
add_filter('pre_option_template', static fn(): string => $preview);
add_action('wp_before_include_template', static function (): void {
    global $_wp_current_template_id;
    header('X-Artex-Fixture-Block-Source: ' . $_wp_current_template_id);
    $template = get_block_template($_wp_current_template_id, 'wp_template');
    if ($template && $template->wp_id) {
        header('X-Artex-Fixture-Block-Hash: ' . hash('sha256', get_post_field('post_content', $template->wp_id, 'raw')));
    }
});
