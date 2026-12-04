<?php

defined('ABSPATH') || exit;

const ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT = 'WordPressTemplateSources@1';

function artexseo_template_discovery_capability(): string {
    $user_id = artexseo_bridge_user_id();
    if (!defined('ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED') || ARTEXSEO_BRIDGE_TEMPLATE_DISCOVERY_ENABLED !== true ||
        $user_id <= 0 || is_multisite() || version_compare(get_bloginfo('version'), '6.9', '<')) {
        return '';
    }
    $user = get_user_by('id', $user_id);
    if (!$user || !user_can($user, 'artexseo_discover_templates')) {
        return '';
    }
    $theme = wp_get_theme();
    $parent = $theme->parent();
    return hash('sha256', wp_json_encode(array(ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT, (int) $user->ID, get_bloginfo('version'),
        $theme->get_stylesheet(), $theme->get('Version'), $theme->get_template(), $parent ? $parent->get('Version') : '',
        defined('ELEMENTOR_VERSION') ? ELEMENTOR_VERSION : '')));
}

function artexseo_template_proof(array $identity): array {
    if (!isset($identity['template_discovery_contract'])) {
        return array();
    }
    $proof = array(ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT, $identity['template_capability_version']);
    if (isset($identity['template_deployment_adapters'])) {
        array_push($proof, ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, $identity['template_deployment_capability_version'],
            implode(',', $identity['template_deployment_adapters']));
        if (isset($identity['template_batch_evidence_contract'])) {
            $proof[] = $identity['template_batch_evidence_contract'];
            if ($identity['template_batch_evidence_contract'] === ARTEXSEO_TEMPLATE_LARGE_BATCH_EVIDENCE_CONTRACT) {
                $proof[] = (string) $identity['template_batch_route_limit'];
            }
        }
    }
    return $proof;
}

function artexseo_template_safe_path(string $path): bool {
    if ($path === '' || $path[0] !== '/' || strlen($path) > 768 || str_contains($path, '//') || strpbrk($path, '?#%\\<>') !== false ||
        preg_match('#[\s\p{Cc}]#u', $path) !== 0 || preg_match('#(?:^|/)\.{1,2}(?:/|$)#', $path) !== 0) {
        return false;
    }
    $first = explode('/', substr($path, 1), 2)[0];
    return !in_array($first, array('wp-admin','wp-json','wp-includes','wp-content','wp-login.php','xmlrpc.php'), true);
}

function artexseo_template_context(): string {
    if (is_front_page()) {
        return is_home() ? 'posts_front_page' : 'static_front_page';
    }
    return match (true) {
        is_home() => 'posts_index', is_page() => 'page', is_single() => 'single', is_post_type_archive() => 'post_type_archive',
        is_category(), is_tag(), is_tax() => 'taxonomy', is_author() => 'author_archive', is_date() => 'date_archive',
        is_search() => 'search', is_404() => 'not_found', default => 'other',
    };
}

function artexseo_template_path_under(string $path, string $base): string {
    $base = realpath($base);
    if ($base === false || !str_starts_with($path, rtrim($base, DIRECTORY_SEPARATOR) . DIRECTORY_SEPARATOR)) {
        return '';
    }
    $relative = str_replace(DIRECTORY_SEPARATOR, '/', substr($path, strlen($base) + 1));
    return strlen($relative) <= 160 && preg_match('#^(?:[a-zA-Z0-9_.-]+/)*[a-zA-Z0-9_.-]+$#D', $relative) === 1 ? $relative : '';
}

function artexseo_template_source(string $id, string $kind, string $role, string $origin, string $hash, array $attributes = array()): array {
    $adapter = match ($kind) {
        'classic_php', 'classic_css' => $origin === 'theme_file' ? 'classic_theme' : 'observe_only',
        'wp_template', 'wp_template_part' => $origin !== 'runtime' ? 'block_theme' : 'observe_only',
        'wp_navigation', 'classic_menu', 'inline_navigation' => 'observe_only',
        default => 'observe_only',
    };
    return array('id' => $id, 'kind' => $kind, 'role' => $role, 'origin' => $origin, 'sha256' => $hash,
        'adapter' => $adapter, 'revision' => hash('sha256', wp_json_encode(array($id, $kind, $origin, $hash, $attributes)))) + $attributes;
}

function artexseo_template_file_source(string $filename, string $kind, string $role, string $block_id = ''): array {
    $path = realpath($filename);
    if ($path === false || !is_file($path) || !is_readable($path)) {
        return array();
    }
    $size = filesize($path);
    if ($size === false || $size > 1024 * 1024 || !in_array(pathinfo($path, PATHINFO_EXTENSION), $kind === 'classic_css' ? array('css') : array('php','html'), true)) {
        return array();
    }
    $locations = array(
        array(get_stylesheet_directory(), get_stylesheet(), 'theme_file'),
        array(get_template_directory(), get_template(), 'theme_file'),
    );
    if ($role === 'root') {
        $locations[] = array(ABSPATH . WPINC . '/theme-compat', '', 'core');
        if (defined('ELEMENTOR_PATH')) {
            $locations[] = array(ELEMENTOR_PATH, '', 'plugin');
        }
    }
    foreach ($locations as list($directory, $theme, $origin)) {
        $relative = artexseo_template_path_under($path, $directory);
        if ($relative === '') {
            continue;
        }
        $hash = hash_file('sha256', $path);
        if (!is_string($hash)) {
            return array();
        }
        if ($role === '') {
            $stem = pathinfo($relative, PATHINFO_FILENAME);
            $role = preg_match('/^(header|footer|navigation|sidebar)(?:-|$)/', $stem, $known) === 1 ? $known[1] : 'include';
        }
        $key = $theme !== '' ? $theme : ($origin === 'plugin' ? 'elementor' : 'wordpress');
        return artexseo_template_source($key . '/' . $relative, $kind, $role, $origin, $hash,
            array('relative_path' => $relative) + ($theme !== '' ? array('theme' => $theme) : array()) +
            ($block_id !== '' ? array('block_id' => $block_id) : array()));
    }
    return array();
}

function artexseo_template_post_source(int $id, string $kind, string $role, string $name, string $theme = ''): array {
    $post = get_post($id);
    if (!$post instanceof WP_Post || $post->post_type !== $kind || $post->post_status !== 'publish' || $post->post_password !== '' ||
        strlen($post->post_content) > 1024 * 1024) {
        return array();
    }
    $last = wp_get_latest_revision_id_and_total_count($id);
    return artexseo_template_source($name, $kind, $role, 'database', hash('sha256', $post->post_content), array(
        'post_id' => $id, 'modified_gmt' => $post->post_modified_gmt, 'native_revision_id' => is_array($last) ? (int) $last['latest_id'] : 0,
    ) + ($theme !== '' ? array('theme' => $theme, 'block_id' => $name) : array()));
}

function artexseo_template_block_source(WP_Block_Template $template, string $role): array {
    if (!in_array($template->type, array('wp_template','wp_template_part'), true) || strlen($template->content ?? '') > 1024 * 1024) {
        return array();
    }
    if ((int) $template->wp_id > 0) {
        return artexseo_template_post_source((int) $template->wp_id, $template->type, $role, $template->id, $template->theme);
    }
    if ($template->source === 'theme' && function_exists('_get_block_template_file')) {
        $file = _get_block_template_file($template->type, $template->slug);
        if (is_array($file) && is_string($file['path'] ?? null)) {
            return artexseo_template_file_source($file['path'], $template->type, $role, $template->id);
        }
    }
    if ($template->source === 'plugin') {
        return artexseo_template_source($template->id, $template->type, $role, 'runtime', hash('sha256', $template->content),
            array('theme' => $template->theme, 'block_id' => $template->id));
    }
    return array();
}

function artexseo_template_main_source(string $filename): array {
    global $_wp_current_template_id, $_wp_current_template_content;
    $canvas = realpath(ABSPATH . WPINC . '/template-canvas.php');
    if ($canvas !== false && realpath($filename) === $canvas) {
        $template = is_string($_wp_current_template_id) ? get_block_template($_wp_current_template_id, 'wp_template') : null;
        return $template instanceof WP_Block_Template ? artexseo_template_effective(artexseo_template_block_source($template, 'root'),
            (string) $_wp_current_template_content) : array();
    }
    return artexseo_template_file_source($filename, 'classic_php', 'root');
}

function artexseo_template_effective(array $source, string $content): array {
    if ($source) {
        $source['effective_sha256'] = hash('sha256', $content);
        $source['revision'] = hash('sha256', $source['revision'] . "\n" . $source['effective_sha256']);
    }
    return $source;
}

function artexseo_template_builder_nodes(array $source, string $parent, int $depth, array &$nodes): bool {
    if (!array_is_list($source) || $depth > 24) {
        return false;
    }
    foreach ($source as $item) {
        if (count($nodes) >= 256 || !is_array($item) || !is_string($item['id'] ?? null) ||
            preg_match('/^[a-zA-Z0-9_-]{1,64}$/D', $item['id']) !== 1 || isset($nodes[$item['id']]) ||
            !is_string($item['elType'] ?? null) || preg_match('/^[a-zA-Z0-9_-]{1,64}$/D', $item['elType']) !== 1 ||
            !is_array($item['elements'] ?? array()) || !is_array($item['settings'] ?? array())) {
            return false;
        }
        $node = array('id' => $item['id'], 'kind' => $item['elType'], 'settings_sha256' => hash('sha256', wp_json_encode($item['settings'] ?? array())));
        if (is_string($item['widgetType'] ?? null) && preg_match('/^[a-zA-Z0-9_-]{1,64}$/D', $item['widgetType']) === 1) {
            $node['widget'] = $item['widgetType'];
        }
        if ($parent !== '') {
            $node['parent'] = $parent;
        }
        $nodes[$item['id']] = $node;
        if (!artexseo_template_builder_nodes($item['elements'] ?? array(), $item['id'], $depth + 1, $nodes)) {
            return false;
        }
    }
    return true;
}

function artexseo_template_builder(int $id): ?array {
    if ($id < 1 || get_post_meta($id, '_elementor_edit_mode', true) !== 'builder') {
        return null;
    }
    $version = defined('ELEMENTOR_VERSION') ? ELEMENTOR_VERSION : '';
    $found = array('type' => 'elementor', 'version' => $version, 'status' => $version === '' ? 'inactive' : 'unsupported_structure');
    if ($version === '') {
        return $found;
    }
    $raw = get_post_meta($id, '_elementor_data', true);
    $settings = get_post_meta($id, '_elementor_page_settings', true);
    if (!is_string($raw) || strlen($raw) > 1024 * 1024) {
        return $found;
    }
    $parsed = json_decode($raw, true, 64);
    $nodes = array();
    if (!is_array($parsed) || !artexseo_template_builder_nodes($parsed, '', 0, $nodes)) {
        return $found;
    }
    $document = class_exists('Elementor\Plugin') ? \Elementor\Plugin::$instance?->documents?->get($id) : null;
    $found['document_type'] = is_callable(array($document, 'get_name')) ? (string) $document->get_name() : (string) get_post_type($id);
    $found['data_version'] = (string) get_post_meta($id, '_elementor_version', true);
    $found['sha256'] = hash('sha256', wp_json_encode(array(hash('sha256', $raw), $settings, $found['document_type'], $found['data_version'])));
    $found['nodes'] = array_values($nodes);
    $found['status'] = 'discovered';
    return $found;
}
