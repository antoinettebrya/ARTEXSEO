<?php

defined('ABSPATH') || exit;
if (wp_get_environment_type() !== 'local') {
    return;
}

if (($_SERVER['HTTP_X_ARTEX_FIXTURE_THEME_PREVIEW'] ?? '') === 'isolated-preview') {
    clearstatcache(true);
    add_filter('pre_option_stylesheet', static fn(): string => 'artex-preview');
    add_filter('pre_option_template', static fn(): string => 'artex-preview');
}

add_filter('template_include', static function (string $template): string {
    if (in_array(get_stylesheet(), array('artex-managed', 'artex-preview'), true) && is_readable($template)) {
        $resolved = realpath($template);
        if ($resolved !== false) {
            header('X-Artex-Fixture-Template-SHA256: ' . hash_file('sha256', $resolved));
        }
    }
    return $template;
}, PHP_INT_MAX);
