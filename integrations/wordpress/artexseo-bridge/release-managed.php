<?php

defined('ABSPATH') || exit;

const ARTEXSEO_INVENTORY_CONTRACT = 'WordPressInventory@1';
const ARTEXSEO_MANAGED_PUBLISH_CONTRACT = 'WordPressPublish@3';
const ARTEXSEO_MANAGED_BODY_CONTRACT = 'WordPressBody@3';
const ARTEXSEO_MANAGED_BODY_REPAIR_CONTRACT = 'WordPressBody@4';

function artexseo_inventory_enabled(): bool {
    return defined('ARTEXSEO_BRIDGE_INVENTORY_ENABLED') && ARTEXSEO_BRIDGE_INVENTORY_ENABLED === true &&
        current_user_can('artexseo_inventory_pages');
}

function artexseo_release_managed_rules(): array {
    if (!defined('ARTEXSEO_BRIDGE_RELEASE_ENABLED') || ARTEXSEO_BRIDGE_RELEASE_ENABLED !== true ||
        !defined('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES') || !current_user_can('artexseo_update_managed_objects')) {
        return array();
    }
    $configured = ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES;
    if (!is_array($configured) || !array_is_list($configured) || count($configured) > 32 || !artexseo_release_storage()) {
        return array();
    }
    $rules = array();
    foreach ($configured as $rule) {
        if (!is_array($rule) || !artexseo_bridge_keys($rule, array('object_type','prefix','fields'), array('static_home')) ||
            !in_array($rule['object_type'], array('post','page'), true) || !is_string($rule['prefix']) ||
            strlen($rule['prefix']) > 159 || !str_ends_with($rule['prefix'], '/') ||
            ($rule['prefix'] !== '/' && !artexseo_release_path_format($rule['prefix'])) || !is_array($rule['fields']) ||
            !array_is_list($rule['fields']) || !$rule['fields'] || count($rule['fields']) !== count(array_unique($rule['fields'], SORT_REGULAR)) ||
            array_filter($rule['fields'], static fn(mixed $field): bool => !in_array($field, array('title','content'), true)) ||
            !post_type_supports($rule['object_type'], 'revisions') ||
            !wp_revisions_enabled((object) array('post_type' => $rule['object_type']))) {
            return array();
        }
        if (array_key_exists('static_home', $rule) && (!is_bool($rule['static_home']) || $rule['static_home'] &&
            ($rule['object_type'] !== 'page' || $rule['prefix'] !== '/' || !artexseo_release_managed_home_storage()))) {
            return array();
        }
        sort($rule['fields']);
        $normalized = array('object_type' => $rule['object_type'], 'prefix' => $rule['prefix'], 'fields' => $rule['fields']);
        if (!empty($rule['static_home'])) {
            $normalized['static_home'] = true;
        }
        if (in_array($normalized, $rules, true)) {
            return array();
        }
        $rules[] = $normalized;
    }
    return $rules;
}

function artexseo_release_managed_proof(array $identity): array {
    $proof = isset($identity['inventory_contract']) ? array(ARTEXSEO_INVENTORY_CONTRACT) : array();
    if (isset($identity['managed_update_contract'])) {
        $rules = array_map(static fn(array $rule): string => $rule['object_type'] . '|' . $rule['prefix'] . '|' .
            implode(':', $rule['fields']) . (!empty($rule['static_home']) ? '|static-home' : ''), $identity['managed_update_rules']);
        array_push($proof, ARTEXSEO_MANAGED_PUBLISH_CONTRACT, ARTEXSEO_MANAGED_BODY_CONTRACT, implode(',', $rules));
        if (isset($identity['managed_body_repair_contract'])) {
            $proof[] = ARTEXSEO_MANAGED_BODY_REPAIR_CONTRACT;
        }
    }
    return $proof;
}

function artexseo_release_managed_authorized(array $identity, mixed $kind, string $path, bool $title = false, bool $body = false): bool {
    if (!artexseo_release_managed_path_format($kind, $path)) {
        return false;
    }
    foreach ($identity['managed_update_rules'] ?? array() as $rule) {
        $matches = !empty($rule['static_home']) ? $path === '/' :
            str_starts_with($path, $rule['prefix']) && strlen($path) > strlen($rule['prefix']);
        if ($rule['object_type'] === $kind && $matches &&
            (!$title || in_array('title', $rule['fields'], true)) && (!$body || in_array('content', $rule['fields'], true))) {
            return true;
        }
    }
    return false;
}

function artexseo_release_managed_path_format(mixed $kind, string $path): bool {
    return in_array($kind, array('post','page'), true) &&
        (artexseo_release_path_format($path) || $kind === 'page' && $path === '/');
}

function artexseo_release_managed_home_storage(): bool {
    global $wpdb;
    $engine = $wpdb->get_var($wpdb->prepare(
        'SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=%s', $wpdb->options));
    return is_string($engine) && strtolower($engine) === 'innodb';
}

function artexseo_inventory_path(string $url, string $origin): string {
    $parsed = wp_parse_url($url);
    if (!is_array($parsed) || isset($parsed['user']) || isset($parsed['pass']) || isset($parsed['query']) || isset($parsed['fragment']) ||
        ($parsed['scheme'] ?? '') . '://' . ($parsed['host'] ?? '') . (isset($parsed['port']) ? ':' . $parsed['port'] : '') !== $origin) {
        return '';
    }
    $path = rawurldecode($parsed['path'] ?? '/');
    return str_starts_with($path, '/') && preg_match('#[\x00-\x1f\x7f]#', $path) === 0 && preg_match('//u', $path) === 1 ? $path : '';
}

// Resolve the native path from trusted rows and lock routing options for
// writes. A managed homepage is only the page currently assigned by WordPress.
function artexseo_release_managed_path(mysqli $db, array $row, bool $lock): string {
    global $wpdb;
    if ($row['post_status'] !== 'publish' || $row['post_password'] !== '' || $row['post_name'] === '') {
        return '';
    }
    if ($row['post_type'] === 'post') {
        $path = artexseo_release_permalink();
        return $path === '' || (int) $row['post_parent'] !== 0 ? '' : str_replace('%postname%', $row['post_name'], $path);
    }
    if ($row['post_type'] !== 'page') {
        return '';
    }
    $options = array();
    $routing = artexseo_bridge_query($db, "SELECT option_name,option_value FROM $wpdb->options
        WHERE option_name IN ('show_on_front','page_on_front','page_for_posts','permalink_structure')
        ORDER BY option_name" . ($lock ? ' FOR UPDATE' : ''));
    while ($option = $routing->fetch_assoc()) {
        $options[$option['option_name']] = $option['option_value'];
    }
    $routing->free();
    if (($options['show_on_front'] ?? '') === 'page') {
        if ((int) $row['ID'] === (int) ($options['page_for_posts'] ?? 0)) {
            return '';
        }
        if ((int) $row['ID'] === (int) ($options['page_on_front'] ?? 0)) {
            return '/';
        }
    }
    if (($options['permalink_structure'] ?? '') === '') {
        return '';
    }
    $names = array($row['post_name']);
    $parent = (int) $row['post_parent'];
    $seen = array((int) $row['ID'] => true);
    while ($parent > 0 && !isset($seen[$parent]) && count($names) < 32) {
        $seen[$parent] = true;
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT post_name,post_parent,post_type,post_status,post_password
            FROM $wpdb->posts WHERE ID=%d" . ($lock ? ' FOR UPDATE' : ''), $parent));
        if (!$row || $row['post_type'] !== 'page' || $row['post_status'] !== 'publish' || $row['post_password'] !== '' || $row['post_name'] === '') {
            return '';
        }
        $names[] = $row['post_name'];
        $parent = (int) $row['post_parent'];
    }
    return $parent !== 0 ? '' : user_trailingslashit('/' . implode('/', array_reverse($names)), 'page');
}

function artexseo_inventory_stamp(mixed $value): bool {
    if (!is_string($value) || strlen($value) !== 20) {
        return false;
    }
    $date = DateTimeImmutable::createFromFormat('!Y-m-d\TH:i:s\Z', $value, new DateTimeZone('UTC'));
    return $date !== false && $date->format('Y-m-d\TH:i:s\Z') === $value;
}

function artexseo_inventory_signed(array $record, string $mode, string $contract, string $nonce, array $identity, string $secret): WP_REST_Response {
    $payload = wp_json_encode($record);
    return artexseo_bridge_uncached(array('payload' => $payload, 'proof' => hash_hmac('sha256', implode("\n",
        array($contract, $mode, $nonce, $identity['site_id'], $identity['remote_site_identity'], $identity['capability_version'],
            hash('sha256', $payload))), $secret)));
}

function artexseo_inventory_valid_proof(mixed $nonce, mixed $until, mixed $proof, array $identity, string $secret, array $prefix, array $fields): bool {
    $now = (int) floor(microtime(true) * 1000);
    return $identity['site_id'] !== '' && artexseo_bridge_uuid($identity['remote_site_identity']) && $secret !== '' &&
        artexseo_bridge_uuid($nonce) && is_string($until) && ctype_digit($until) && (int) $until > $now && (int) $until <= $now + 12000 &&
        artexseo_bridge_hash($proof) && hash_equals(hash_hmac('sha256', implode("\n", array_merge($prefix,
            array($nonce, $until, $identity['site_id'], $identity['remote_site_identity'], $identity['capability_version']), $fields)), $secret), $proof);
}

function artexseo_release_inventory(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $identity = artexseo_release_identity_record();
    $secret = artexseo_bridge_secret();
    $nonce = $request->get_param('challenge');
    $after = $request->get_param('after_id');
    $through = $request->get_param('through_id');
    $modified = $request->get_param('modified_since');
    $snapshot = $request->get_param('snapshot_at');
    $limit = $request->get_param('limit');
    if (!isset($identity['inventory_contract']) || !is_string($after) || !ctype_digit($after) || !is_string($through) ||
        !ctype_digit($through) || (int) $after > (int) $through || !is_string($limit) || !ctype_digit($limit) ||
        (int) $limit < 1 || (int) $limit > 50 || ($modified !== '' && !artexseo_inventory_stamp($modified)) ||
        ($snapshot === '' ? ($after !== '0' || $through !== '0') : (!artexseo_inventory_stamp($snapshot) || (int) $after < 1)) ||
        !artexseo_inventory_valid_proof($nonce, $request->get_param('expires_ms'), $request->get_param('proof'), $identity, $secret,
            array(ARTEXSEO_INVENTORY_CONTRACT, 'request'), array($after, $through, $modified, $snapshot, $limit))) {
        return artexseo_bridge_error('inventory_scope', 403);
    }
    $now = gmdate('Y-m-d\TH:i:s\Z');
    if ($snapshot !== '' && $snapshot > $now || $modified !== '' && $modified > ($snapshot === '' ? $now : $snapshot)) {
        return artexseo_bridge_error('inventory_window', 409);
    }
    if (!artexseo_bridge_storage()) {
        return artexseo_bridge_error('storage', 503);
    }
    try {
        $db = $wpdb->dbh;
        if ($snapshot === '') {
            $snapshot = $now;
            $max = artexseo_bridge_row($db, "SELECT COALESCE(MAX(ID),0) AS through_id FROM $wpdb->posts");
            $through = $max['through_id'];
        }
        $since = $modified === '' ? '0000-00-00 00:00:00' : str_replace('T', ' ', substr($modified, 0, -1));
        $until = str_replace('T', ' ', substr($snapshot, 0, -1));
        $rows = artexseo_bridge_query($db, $wpdb->prepare("SELECT * FROM $wpdb->posts
            WHERE ID>%d AND ID<=%d AND post_type IN ('post','page') AND post_status='publish' AND post_password=''
              AND post_modified_gmt>=%s AND post_modified_gmt<%s ORDER BY ID LIMIT %d", $after, $through, $since, $until, (int) $limit + 1));
        $items = array();
        $more = $rows->num_rows > (int) $limit;
        while (count($items) < (int) $limit && ($row = $rows->fetch_assoc())) {
            $id = (int) $row['ID'];
            $url = get_permalink($id) ?: '';
            $path = artexseo_inventory_path($url, $identity['origin']);
            $revision = artexseo_release_revision($db, $id, false);
            $featured = null;
            try {
                $featured = artexseo_release_featured($db, $id, false)[1];
            } catch (DomainException $error) {
                // Another object's inconsistent thumbnail metadata cannot starve this page of the inventory.
            }
            $format = has_blocks($row['post_content']) ? 'gutenberg' : 'classic';
            $capability = 'scope_excluded';
            if (!artexseo_release_managed_path_format($row['post_type'], $path) || $path !== artexseo_release_managed_path($db, $row, false)) {
                $capability = 'unsupported_permalink';
            } elseif (artexseo_release_managed_authorized($identity, $row['post_type'], $path)) {
                $capability = $featured === null ? 'unsupported_thumbnail' :
                    (artexseo_release_managed_body_supported($id, $row['post_content']) ? 'managed_update' : 'unsupported_body');
            }
            $items[] = array('id' => $id, 'object_type' => $row['post_type'], 'author_id' => (int) $row['post_author'],
                'status' => $row['post_status'], 'url' => $url, 'path' => $path,
                'title' => wp_html_excerpt(wp_strip_all_tags($row['post_title']), 256),
                'modified_at' => str_replace(' ', 'T', artexseo_bridge_modified_gmt($row)) . 'Z',
                'version' => artexseo_release_version($row, $revision, $featured), 'body_format' => $format, 'capability' => $capability);
        }
        $rows->free();
        $next = $more ? array('after_id' => (int) end($items)['id'], 'through_id' => (int) $through,
            'modified_since' => $modified, 'snapshot_at' => $snapshot) : null;
        return artexseo_inventory_signed(array('items' => $items, 'next' => $next, 'complete' => !$more, 'snapshot_at' => $snapshot),
            'response', ARTEXSEO_INVENTORY_CONTRACT, $nonce, $identity, $secret);
    } catch (Throwable $error) {
        return artexseo_bridge_error('inventory_storage', 503);
    }
}

function artexseo_release_managed_object(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $identity = artexseo_release_identity_record();
    $secret = artexseo_bridge_secret();
    $nonce = $request->get_param('challenge');
    $id = (int) $request['id'];
    $kind = $request->get_param('kind');
    $path = $request->get_param('path');
    $seo = $request->get_param('seo_metadata');
    $contract = $seo === '1' ? ARTEXSEO_SEO_PUBLISH_CONTRACT : ARTEXSEO_MANAGED_PUBLISH_CONTRACT;
    if (!in_array($seo, array(null, '1'), true) || !is_string($path) || !artexseo_release_managed_path_format($kind, $path) ||
        (!isset($identity['inventory_contract']) && !artexseo_release_managed_authorized($identity, $kind, $path)) ||
        !artexseo_inventory_valid_proof($nonce, $request->get_param('expires_ms'), $request->get_param('proof'), $identity, $secret,
            array($contract, 'read'), array($kind, $id, $path))) {
        return artexseo_bridge_error('permit', 403);
    }
    if (!artexseo_bridge_storage()) {
        return artexseo_bridge_error('storage', 503);
    }
    $seo_identity = $seo === '1' ? artexseo_release_seo_identity() : array();
    if ($seo_identity && $seo_identity['seo_metadata_state'] !== 'supported') {
        return artexseo_bridge_error('seo_adapter_changed', 409);
    }
    $db = $wpdb->dbh;
    try {
        artexseo_bridge_query($db, 'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ');
        if (!$db->begin_transaction(MYSQLI_TRANS_START_READ_ONLY)) {
            throw new RuntimeException('storage');
        }
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d", $id));
        $url = $row ? (get_permalink($id) ?: '') : '';
        if (!$row || $row['post_type'] !== $kind || $row['post_status'] !== 'publish' || $row['post_password'] !== '' ||
            artexseo_inventory_path($url, $identity['origin']) !== $path ||
            ($path === '/' && artexseo_release_managed_path($db, $row, false) !== '/')) {
            $db->rollback();
            return artexseo_bridge_error('target_absent', 404);
        }
        $revision = artexseo_release_revision($db, $id, false);
        $featured = artexseo_release_featured($db, $id, false)[1];
        $revision_featured = $revision ? artexseo_release_featured($db, (int) $revision['ID'], false)[1] : null;
        $seo_fields = $seo_identity ? artexseo_release_seo_fields(artexseo_release_seo_rows($db, $id, false), $seo_identity) : array();
        if (!$db->commit()) {
            throw new RuntimeException('storage');
        }
        $data = array('remote_object_id' => $id, 'remote_object_type' => $kind, 'user_id' => (int) $row['post_author'],
            'modified_gmt' => str_replace(' ', 'T', artexseo_bridge_modified_gmt($row)), 'url' => $url,
            'remote_version' => artexseo_release_version($row, $revision, $featured), 'remote_revision_id' => (int) ($revision['ID'] ?? 0),
            'fields' => artexseo_release_fields($row, $featured) + $seo_fields, 'revision_fields_hash' => $revision ? artexseo_bridge_fields_hash(
                artexseo_release_fields($revision + array('post_status' => 'publish'), $revision_featured)) : '');
        return artexseo_inventory_signed($data, 'object', $contract, $nonce, $identity, $secret);
    } catch (Throwable $error) {
        $db->rollback();
        return $error instanceof DomainException ? artexseo_bridge_error($error->getMessage(), 409) : artexseo_bridge_error('storage', 503);
    }
}
