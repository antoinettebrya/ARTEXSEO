<?php

defined('ABSPATH') || exit;

const ARTEXSEO_SEO_PUBLISH_CONTRACT = 'WordPressPublish@4';
const ARTEXSEO_SEO_ADAPTER = 'bridge_native';
const ARTEXSEO_SEO_ADAPTER_REVISION = 'BridgeNativeSEO@1';
const ARTEXSEO_SEO_META_KEYS = array('meta_description' => '_artexseo_meta_description', 'seo_title' => '_artexseo_seo_title');

function artexseo_release_seo_output_owner(array $active): string {
    $providers = array(
        'Yoast SEO' => array('WPSEO_VERSION', 'wordpress-seo(?:-premium)?'),
        'Rank Math' => array('RANK_MATH_VERSION', 'seo-by-rank-math(?:-pro)?'),
        'AIOSEO' => array('AIOSEO_VERSION', '(?:all-in-one-seo-pack|aioseo)(?:-pro)?'),
        'SEOPress' => array('SEOPRESS_VERSION', 'wp-seopress(?:-pro)?'),
        'The SEO Framework' => array('THE_SEO_FRAMEWORK_VERSION', 'autodescription|the-seo-framework(?:-extension-manager)?'),
        'Slim SEO' => array('SLIM_SEO_VER', 'slim-seo(?:-pro)?'),
        'Squirrly SEO' => array('SQUIRRLY_VERSION_ID', 'squirrly-seo(?:-pro)?'),
        'SmartCrawl' => array('SMARTCRAWL_VERSION', 'smartcrawl-seo|wpmu-dev-seo'),
    );
    foreach ($providers as $label => [$marker, $slugs]) {
        if (defined($marker)) {
            return $label;
        }
        foreach ($active as $plugin) {
            if (is_string($plugin) && preg_match('#^(?:' . $slugs . ')(?:/|\.php$)#iD', $plugin)) {
                return $label;
            }
        }
    }
    return '';
}

function artexseo_release_seo_identity(?array $options = null): array {
    $supported = array_keys(ARTEXSEO_SEO_META_KEYS);
    $fields = defined('ARTEXSEO_BRIDGE_SEO_METADATA_FIELDS') ? ARTEXSEO_BRIDGE_SEO_METADATA_FIELDS : $supported;
    $state = 'disabled';
    $reason = 'disabled_by_config';
    $owner = '';
    $stylesheet = $options === null ? get_stylesheet() : ($options['stylesheet'] ?? '');
    $template = $options === null ? get_template() : ($options['template'] ?? '');
    $active = $options === null ? get_option('active_plugins', array()) : maybe_unserialize($options['active_plugins'] ?? '');
    $active = is_array($active) ? $active : array();
    if (is_array($fields) && array_is_list($fields) &&
        !array_filter($fields, static fn(mixed $field): bool => !in_array($field, $supported, true))) {
        sort($fields, SORT_STRING);
    }
    if (defined('ARTEXSEO_BRIDGE_SEO_METADATA_ENABLED') && ARTEXSEO_BRIDGE_SEO_METADATA_ENABLED === true) {
        $owner = artexseo_release_seo_output_owner($active);
        $state = 'unsupported';
        if ($owner !== '') {
            $reason = 'seo_plugin_conflict';
        } elseif ($fields !== $supported || is_multisite()) {
            $reason = 'metadata_configuration_unsupported';
        } elseif (!current_theme_supports('title-tag') ||
            (has_action('wp_head', '_wp_render_title_tag') === false && has_action('wp_head', '_block_template_render_title_tag') === false) ||
            has_filter('pre_get_document_title')) {
            $reason = 'title_renderer_unsupported';
        } else {
            $state = 'supported';
            $reason = '';
            $owner = ARTEXSEO_SEO_ADAPTER;
        }
    }
    $fields = $state === 'supported' ? $fields : array();
    $theme = wp_get_theme($stylesheet);
    $revision = hash('sha256', wp_json_encode(array(ARTEXSEO_SEO_PUBLISH_CONTRACT, ARTEXSEO_SEO_ADAPTER, ARTEXSEO_SEO_ADAPTER_REVISION, $state, $reason, $owner,
        $fields, get_bloginfo('version'), $stylesheet, $theme->get('Version'), $template, $theme->parent() ? $theme->parent()->get('Version') : '')));
    return array('seo_metadata_contract' => ARTEXSEO_SEO_PUBLISH_CONTRACT, 'seo_metadata_state' => $state,
        'seo_metadata_adapter' => ARTEXSEO_SEO_ADAPTER, 'seo_metadata_capability_version' => $revision, 'seo_metadata_fields' => $fields,
        'seo_metadata_reason' => $reason, 'seo_metadata_output_owner' => $owner);
}

function artexseo_release_seo_proof(array $identity): array {
    return isset($identity['seo_metadata_contract']) ? array($identity['seo_metadata_contract'], $identity['seo_metadata_state'],
        $identity['seo_metadata_adapter'], $identity['seo_metadata_capability_version'], implode(',', $identity['seo_metadata_fields']),
        $identity['seo_metadata_reason'], $identity['seo_metadata_output_owner']) : array();
}

function artexseo_release_seo_allowed(array $identity, array $fields): bool {
    return $identity['seo_metadata_state'] === 'supported' && ($fields['seo_adapter'] ?? '') === $identity['seo_metadata_adapter'] &&
        ($fields['seo_adapter_version'] ?? '') === $identity['seo_metadata_capability_version'];
}

function artexseo_release_seo_storage(): bool {
    return artexseo_bridge_storage() && artexseo_release_managed_home_storage();
}

function artexseo_release_seo_lock_adapter(mysqli $db, array $fields): array {
    global $wpdb;
    if (!artexseo_release_seo_storage()) {
        throw new RuntimeException('storage');
    }
    $rows = artexseo_bridge_query($db, "SELECT option_name,option_value FROM $wpdb->options
        WHERE option_name IN ('active_plugins','stylesheet','template') ORDER BY option_name FOR UPDATE");
    $options = array();
    while ($row = $rows->fetch_assoc()) {
        $options[$row['option_name']] = $row['option_value'];
    }
    $rows->free();
    $identity = artexseo_release_seo_identity($options);
    if (!artexseo_release_seo_allowed($identity, $fields)) {
        throw new DomainException('seo_adapter_changed');
    }
    return $identity;
}

function artexseo_release_seo_text(string $field, mixed $value): bool {
    $title = $field === 'seo_title';
    return is_string($value) && strlen($value) <= ($title ? 512 : 2048) &&
        preg_match($title ? '/\A.{0,140}\z/us' : '/\A.{0,260}\z/us', $value) === 1 &&
        preg_match('/[<>\p{Cc}]|\A\p{Z}|\p{Z}\z/u', $value) === 0;
}

function artexseo_release_seo_head(mixed $head): array {
    if (!is_array($head) || !artexseo_bridge_keys($head, array('title_count','title','description_count','description'))) {
        throw new DomainException('seo_head_scope');
    }
    foreach (array('title','description') as $name) {
        $count = $head[$name . '_count'];
        $text = $head[$name];
        if (!is_int($count) || $count < 0 || $count > 64 || !is_string($text) || strlen($text) > 8192 ||
            preg_match('//u', $text) !== 1 || str_contains($text, "\0") || ($count === 0 && $text !== '')) {
            throw new DomainException('seo_head_scope');
        }
    }
    return array('title_count' => $head['title_count'], 'title' => $head['title'],
        'description_count' => $head['description_count'], 'description' => $head['description']);
}

function artexseo_release_seo_check_parent(array $wire, array $parent): void {
    $seo = $wire['contract_version'] === ARTEXSEO_SEO_PUBLISH_CONTRACT;
    if ($seo !== ($parent['contract_version'] === ARTEXSEO_SEO_PUBLISH_CONTRACT) ||
        ($seo && (($parent['seo_metadata_adapter'] ?? '') !== $wire['fields']['seo_adapter'] ||
            ($parent['seo_metadata_capability_version'] ?? '') !== $wire['fields']['seo_adapter_version'] ||
            (isset($wire['seo_original_head']) && ($parent['seo_original_head'] ?? null) !== artexseo_release_seo_head($wire['seo_original_head']))))) {
        throw new DomainException('parent_changed');
    }
}

function artexseo_release_seo_rows(mysqli $db, int $id, bool $lock): array {
    global $wpdb;
    $rows = artexseo_bridge_query($db, $wpdb->prepare("SELECT meta_id,meta_key,meta_value FROM $wpdb->postmeta
        WHERE post_id=%d AND meta_key IN (%s,%s) ORDER BY meta_key,meta_id" . ($lock ? ' FOR UPDATE' : ''),
        $id, ARTEXSEO_SEO_META_KEYS['meta_description'], ARTEXSEO_SEO_META_KEYS['seo_title']));
    $out = array();
    try {
        while ($row = $rows->fetch_assoc()) {
            $field = array_search($row['meta_key'], ARTEXSEO_SEO_META_KEYS, true);
            if ($field === false || isset($out[$field]) || !artexseo_release_seo_text($field, $row['meta_value'])) {
                throw new DomainException('seo_metadata_conflict');
            }
            $out[$field] = $row;
        }
    } finally {
        $rows->free();
    }
    return $out;
}

function artexseo_release_seo_fields(array $rows, array $identity): array {
    return array('seo_adapter' => $identity['seo_metadata_adapter'], 'seo_adapter_version' => $identity['seo_metadata_capability_version']) +
        array_map(static fn(array $row): string => $row['meta_value'], $rows);
}

function artexseo_release_seo_changed(array $fields, array $rows, array $identity): bool {
    $changed = false;
    foreach (ARTEXSEO_SEO_META_KEYS as $field => $key) {
        if (($fields[$field] ?? null) !== ($rows[$field]['meta_value'] ?? null)) {
            if (!in_array($field, $identity['seo_metadata_fields'], true)) {
                throw new DomainException('seo_field_forbidden');
            }
            $changed = true;
        }
    }
    return $changed;
}

function artexseo_release_seo_save(mysqli $db, int $id, array $prior, array $fields): void {
    global $wpdb;
    foreach (ARTEXSEO_SEO_META_KEYS as $field => $key) {
        $old = $prior[$field] ?? null;
        if (($fields[$field] ?? null) === ($old['meta_value'] ?? null)) {
            continue;
        }
        if (!array_key_exists($field, $fields)) {
            artexseo_bridge_query($db, $wpdb->prepare("DELETE FROM $wpdb->postmeta WHERE meta_id=%d", (int) $old['meta_id']));
        } elseif ($old !== null) {
            artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->postmeta SET meta_value=%s WHERE meta_id=%d", $fields[$field], (int) $old['meta_id']));
        } else {
            artexseo_bridge_query($db, $wpdb->prepare("INSERT INTO $wpdb->postmeta(post_id,meta_key,meta_value) VALUES(%d,%s,%s)", $id, $key, $fields[$field]));
        }
    }
}

function artexseo_release_seo_public(string $field): ?string {
    if (!defined('ARTEXSEO_BRIDGE_SEO_METADATA_ENABLED') || ARTEXSEO_BRIDGE_SEO_METADATA_ENABLED !== true ||
        !is_singular(array('post','page')) || is_preview()) {
        return null;
    }
    $post = get_queried_object();
    if (!$post instanceof WP_Post || $post->post_status !== 'publish' || $post->post_password !== '') {
        return null;
    }
    $identity = artexseo_release_seo_identity();
    if ($identity['seo_metadata_state'] !== 'supported' || !in_array($field, $identity['seo_metadata_fields'], true)) {
        return null;
    }
    // The WP cache holds raw strings; its public metadata API interprets
    // serialization-shaped strings. Render the exact plain approved bytes.
    $meta = wp_cache_get($post->ID, 'post_meta');
    if ($meta === false) {
        $meta = update_meta_cache('post', array($post->ID))[$post->ID] ?? array();
    }
    $values = $meta[ARTEXSEO_SEO_META_KEYS[$field]] ?? array();
    return is_array($values) && count($values) === 1 && artexseo_release_seo_text($field, $values[0]) ?
        htmlspecialchars($values[0], ENT_QUOTES | ENT_SUBSTITUTE | ENT_HTML5, 'UTF-8', true) : null;
}

add_filter('document_title', static fn(string $title): string => artexseo_release_seo_public('seo_title') ?? $title, PHP_INT_MAX);
add_action('wp_head', static function (): void {
    $description = artexseo_release_seo_public('meta_description');
    if ($description !== null) {
        echo '<meta name="description" content="' . $description . '">' . "\n";
    }
});
