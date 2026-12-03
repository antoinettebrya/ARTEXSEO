<?php

defined('ABSPATH') || exit;

if (wp_get_environment_type() !== 'local') {
    return;
}

// The same shared part renders on every batch route. On one route a genuine
// render filter suppresses the styled group in both the live and preview theme.
$batch_path = parse_url($_SERVER['REQUEST_URI'] ?? '', PHP_URL_PATH);
if (is_string($batch_path) && preg_match('#^/shared-batch-[0-9]{2}/$#D', $batch_path) === 1) {
    add_action('wp_head', static function (): void {
        echo '<style>.artex-batch-original { padding: 11px; } .artex-batch-candidate { padding: 23px; }</style>';
    });
    if ($batch_path === '/shared-batch-13/') {
        add_filter('render_block_core/group', static function (string $html, array $block): string {
            $name = $block['attrs']['className'] ?? '';
            return in_array($name, array('artex-batch-original','artex-batch-candidate','artex-batch-remove'), true) ? '' : $html;
        }, 10, 2);
    }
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
