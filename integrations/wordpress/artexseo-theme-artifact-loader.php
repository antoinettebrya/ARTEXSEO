<?php
/**
 * Plugin Name: ARTEXSEO managed classic theme loader
 * Description: Pin each WordPress request to a verified theme artifact generation.
 */

defined('ABSPATH') || exit;

add_action('muplugins_loaded', static function (): void {
    if (!defined('ARTEXSEO_THEME_ARTIFACT_ROOT') || !defined('ARTEXSEO_THEME_ARTIFACT_STYLESHEET') ||
        !is_string(ARTEXSEO_THEME_ARTIFACT_ROOT) || !str_starts_with(ARTEXSEO_THEME_ARTIFACT_ROOT, '/') ||
        !is_string(ARTEXSEO_THEME_ARTIFACT_STYLESHEET) ||
        preg_match('/^[a-z][a-z0-9_-]{0,63}$/D', ARTEXSEO_THEME_ARTIFACT_STYLESHEET) !== 1) {
        return;
    }
    $stylesheet = ARTEXSEO_THEME_ARTIFACT_STYLESHEET;
    if (get_stylesheet() !== $stylesheet || get_template() !== $stylesheet) {
        return;
    }

    // Reused PHP workers may cache both the active path and its resolved target.
    // Resolve once before WordPress defines TEMPLATEPATH and loads functions.php.
    clearstatcache(true);
    $root = realpath(ARTEXSEO_THEME_ARTIFACT_ROOT);
    $alias = get_theme_root($stylesheet) . '/' . $stylesheet;
    $pointer = $root === false ? false : readlink($root . '/current');
    if ($pointer === false || preg_match('#^versions/[0-9a-f]{64}$#D', $pointer) !== 1 ||
        readlink($alias) !== $root . '/current') {
        wp_die('Managed theme generation unavailable.', '', array('response' => 503));
    }
    $generation = $root . '/' . $pointer;
    if (!is_dir($generation) || realpath($generation) !== $generation) {
        wp_die('Managed theme generation unavailable.', '', array('response' => 503));
    }
    $pin = static fn(string $directory, string $slug): string => $slug === $stylesheet ? $generation : $directory;
    add_filter('stylesheet_directory', $pin, PHP_INT_MAX, 2);
    add_filter('template_directory', $pin, PHP_INT_MAX, 2);
    add_filter('template_include', static function (string $template) use ($root, $alias, $generation): string {
        if (str_starts_with($template, $alias . '/')) {
            $relative = substr($template, strlen($alias) + 1);
        } elseif (str_starts_with($template, $root . '/versions/') &&
            preg_match('#^[0-9a-f]{64}/(.+)$#D', substr($template, strlen($root . '/versions/')), $parts)) {
            $relative = $parts[1];
        } else {
            return $template;
        }
        clearstatcache(true);
        $resolved = realpath($generation . '/' . $relative);
        if ($resolved === false || !str_starts_with($resolved, $generation . '/')) {
            wp_die('Managed theme template unavailable.', '', array('response' => 503));
        }
        return $resolved;
    }, PHP_INT_MAX);
}, PHP_INT_MAX);
