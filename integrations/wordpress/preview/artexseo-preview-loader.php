<?php
/**
 * Plugin Name: ARTEXSEO isolated Classic preview
 * Description: Load the verified generation only inside an explicitly enabled WordPress snapshot.
 */

defined('ABSPATH') || exit;

add_action('muplugins_loaded', static function (): void {
    $target_header = $_SERVER['HTTP_X_ARTEXSEO_PREVIEW'] ?? '';
    if ($target_header === '') {
        return;
    }
    $reject = static function (): never {
        wp_die('Classic preview authorization unavailable.', '', array('response' => 403));
    };
    if (!in_array(wp_get_environment_type(), array('local', 'development'), true) ||
        !defined('ARTEXSEO_PREVIEW_ENABLED') || ARTEXSEO_PREVIEW_ENABLED !== true ||
        !defined('ARTEXSEO_PREVIEW_ROOT') || !defined('ARTEXSEO_PREVIEW_SITE') ||
        !defined('ARTEXSEO_PREVIEW_THEME') || !defined('ARTEXSEO_PREVIEW_KEY_FILE') ||
        !is_string(ARTEXSEO_PREVIEW_ROOT) || !str_starts_with(ARTEXSEO_PREVIEW_ROOT, '/') ||
        !is_string(ARTEXSEO_PREVIEW_SITE) || preg_match('/^[a-z0-9][a-z0-9_-]{0,63}$/D', ARTEXSEO_PREVIEW_SITE) !== 1 ||
        !is_string(ARTEXSEO_PREVIEW_THEME) || preg_match('/^[a-z][a-z0-9_-]{0,63}$/D', ARTEXSEO_PREVIEW_THEME) !== 1 ||
        !is_string(ARTEXSEO_PREVIEW_KEY_FILE) || !str_starts_with(ARTEXSEO_PREVIEW_KEY_FILE, '/') ||
        !in_array($_SERVER['REQUEST_METHOD'] ?? '', array('GET', 'HEAD'), true) ||
        !is_string($target_header) ||
        preg_match('/^([0-9a-f]{64})\.([0-9]{10})\.([0-9a-f]{64})$/D', $target_header, $parts) !== 1) {
        $reject();
    }
    [, $digest, $issued, $signature] = $parts;
    if ((int) $issued < time() - 30 || (int) $issued > time() + 5) {
        $reject();
    }
    $secret = is_file(ARTEXSEO_PREVIEW_KEY_FILE) ? @file_get_contents(ARTEXSEO_PREVIEW_KEY_FILE, false, null, 0, 128) : false;
    if ($secret === false || preg_match('/^[0-9a-f]{64}$/D', trim($secret)) !== 1 ||
        !hash_equals(hash_hmac('sha256', implode("\n", array('artexseo-preview-v1', ARTEXSEO_PREVIEW_SITE,
            ARTEXSEO_PREVIEW_THEME, $digest, $issued)), hex2bin(trim($secret))), $signature)) {
        $reject();
    }
    clearstatcache(true);
    $root = realpath(ARTEXSEO_PREVIEW_ROOT);
    $generation = $root . '/versions/' . $digest;
    $theme = ARTEXSEO_PREVIEW_THEME;
    if ($root !== ARTEXSEO_PREVIEW_ROOT || realpath($generation) !== $generation || !is_dir($generation) ||
        get_stylesheet() !== $theme || get_template() !== $theme) {
        $reject();
    }
    $prefix = '/wp-content/artexseo-preview-assets/' . $theme . '/';
    $uri = wp_parse_url($_SERVER['REQUEST_URI'] ?? '', PHP_URL_PATH);
    if (!is_string($uri)) {
        $reject();
    }
    header('Cache-Control: private, no-store', true);
    if (str_starts_with($uri, $prefix)) {
        $types = array('css' => 'text/css', 'png' => 'image/png', 'webp' => 'image/webp',
            'jpg' => 'image/jpeg', 'jpeg' => 'image/jpeg', 'gif' => 'image/gif',
            'woff' => 'font/woff', 'woff2' => 'font/woff2');
        $relative = substr($uri, strlen($prefix));
        $media = $types[pathinfo($relative, PATHINFO_EXTENSION)] ?? null;
        $file = $generation . '/' . $relative;
        if ($media === null || preg_match('#^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(?:/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)*$#D', $relative) !== 1 ||
            realpath($file) !== $file || !is_file($file) || filesize($file) > 1024 * 1024) {
            $reject();
        }
        header('Content-Type: ' . $media);
        header('X-Content-Type-Options: nosniff');
        if ($_SERVER['REQUEST_METHOD'] === 'GET') {
            readfile($file);
        }
        exit;
    }
    if (preg_match('#^/(?:wp-admin|wp-json|wp-login\.php)(?:/|$)#D', $uri) === 1) {
        $reject();
    }
    $alias = get_theme_root($theme) . '/' . $theme;
    $pin = static fn(string $directory, string $slug): string => $slug === $theme ? $generation : $directory;
    add_filter('stylesheet_directory', $pin, PHP_INT_MAX, 2);
    add_filter('template_directory', $pin, PHP_INT_MAX, 2);
    $assets = untrailingslashit(home_url($prefix));
    add_filter('stylesheet_directory_uri', static fn(string $uri, string $slug): string => $slug === $theme ? $assets : $uri, PHP_INT_MAX, 2);
    add_filter('template_directory_uri', static fn(string $uri, string $slug): string => $slug === $theme ? $assets : $uri, PHP_INT_MAX, 2);
    add_filter('template_include', static function (string $template) use ($alias, $generation, $reject): string {
        if (str_starts_with($template, $alias . '/')) {
            $template = $generation . '/' . substr($template, strlen($alias) + 1);
        }
        if (!str_starts_with($template, $generation . '/') || realpath($template) !== $template || !is_file($template)) {
            $reject();
        }
        header('X-Artexseo-Preview-Template: ' . hash_file('sha256', $template));
        header('X-Artexseo-Preview-Wordpress: ' . get_bloginfo('version'));
        return $template;
    }, PHP_INT_MAX);
}, PHP_INT_MAX);
