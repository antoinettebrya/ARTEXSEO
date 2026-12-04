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
            header('X-Artex-Fixture-PHP-UID: ' . (function_exists('posix_geteuid') ? posix_geteuid() : fileowner('/proc/self')));
        }
    }
    // Only the real public late-route read of the newly deployed stylesheet
    // fails. Signed evidence and isolated preview remain independently usable.
    $late = get_option('artexseo_fixture_classic_fault_path', '');
    if ($late !== '' && get_stylesheet() === 'artex-managed' && !isset($_GET['_artexseo_template_probe']) &&
        wp_parse_url($_SERVER['REQUEST_URI'] ?? '', PHP_URL_PATH) === $late) {
        $stylesheet = file_get_contents(get_stylesheet_directory() . '/style.css');
        if (is_string($stylesheet) && str_contains($stylesheet, '#afc3d6')) {
            status_header(500);
            header('X-Artex-Fixture-Classic-Fault: late-public');
        }
    }
    return $template;
}, PHP_INT_MAX);
