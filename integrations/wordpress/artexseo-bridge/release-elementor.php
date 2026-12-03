<?php
if (!defined('ABSPATH')) {
    exit;
}

const ARTEXSEO_ELEMENTOR_DOCUMENT = 'ElementorDocument@1';
const ARTEXSEO_ELEMENTOR_EDITS = 'ElementorEdits@1';
const ARTEXSEO_ELEMENTOR_PLAN = 'ElementorDeploymentPlan@1';
const ARTEXSEO_ELEMENTOR_VERSION = '4.4.2';

// Hash the native settings as well as the complete element tree. Defaults,
// dynamic values and third-party widget data stay in WordPress.
function artexseo_elementor_hash(array $data): string {
    return hash('sha256', wp_json_encode(artexseo_elementor_canonical($data), JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE));
}

function artexseo_elementor_canonical(array $value): array {
    if (!array_is_list($value)) {
        ksort($value, SORT_STRING);
    }
    foreach ($value as &$child) {
        if (is_array($child)) {
            $child = artexseo_elementor_canonical($child);
        }
    }
    return $value;
}

function artexseo_elementor_document(int $id): \Elementor\Core\Base\Document {
    if ($id <= 0 || !defined('ELEMENTOR_VERSION') || ELEMENTOR_VERSION !== ARTEXSEO_ELEMENTOR_VERSION ||
        !did_action('elementor/loaded') || !class_exists('Elementor\Plugin')) {
        throw new DomainException('elementor_version_unsupported');
    }
    $document = \Elementor\Plugin::$instance->documents->get($id, false);
    if (!$document || (int) $document->get_main_id() !== $id || !$document->is_built_with_elementor()) {
        throw new DomainException('elementor_document_absent');
    }
    $post = $document->get_post();
    if (!in_array($post->post_type, array('post', 'page'), true) || $post->post_status !== 'publish' ||
        $post->post_password !== '' || !in_array($document->get_name(), array('wp-post', 'wp-page'), true)) {
        throw new DomainException('elementor_document_type_unsupported');
    }
    return $document;
}

function artexseo_elementor_snapshot(int $id): array {
    $document = artexseo_elementor_document($id);
    $post = $document->get_post();
    $elements = $document->get_elements_data();
    $settings = $document->get_meta('_elementor_page_settings');
    if (!is_array($elements) || !array_is_list($elements) || !$elements || strlen(wp_json_encode($elements)) > 384000 ||
        strlen(wp_json_encode($settings)) > 32000) {
        throw new DomainException('elementor_document_limit');
    }
    $url = get_permalink($id);
    if (!$url || !is_string($url)) {
        throw new DomainException('elementor_document_url');
    }
    $identity = array(
        'contract_version' => ARTEXSEO_ELEMENTOR_DOCUMENT,
        'engine_version' => ELEMENTOR_VERSION,
        'document_type' => $document->get_name(),
        'object_id' => $id,
        'object_type' => $post->post_type,
        'author_id' => (int) $post->post_author,
        'url' => $url,
    );
    $slots = array();
    $seen = array();
    artexseo_elementor_nodes($elements, array(), $slots, $seen);
    if (count($slots) > 256) {
        throw new DomainException('elementor_document_slot_limit');
    }
    $identity['source_hash'] = artexseo_elementor_source($identity, $settings, $elements);
    $identity['slots'] = array_values(array_map(static function (array $slot): array {
        unset($slot['address']);
        return $slot;
    }, $slots));
    return array('snapshot' => $identity, 'document' => $document, 'elements' => $elements, 'settings' => $settings, 'slots' => $slots);
}

function artexseo_elementor_source(array $identity, mixed $settings, array $elements): string {
    unset($identity['source_hash'], $identity['slots']);
    return artexseo_elementor_hash(array('document' => $identity, 'settings' => $settings, 'elements' => $elements));
}

function artexseo_elementor_nodes(array $nodes, array $address, array &$slots, array &$seen, bool $protected = false): void {
    if (count($address) > 24 || !array_is_list($nodes)) {
        throw new DomainException('elementor_document_depth');
    }
    foreach ($nodes as $index => $node) {
        if (!is_array($node) || !is_string($node['id'] ?? null) || !preg_match('/^[a-f0-9]{5,16}$/D', $node['id']) ||
            isset($seen[$node['id']]) || count($seen) >= 320 || !is_string($node['elType'] ?? null) ||
            !is_array($node['settings'] ?? null) || !is_array($node['elements'] ?? null)) {
            throw new DomainException('elementor_document_shape');
        }
        $id = $node['id'];
        $seen[$id] = true;
        $node_address = array_merge($address, array($index));
        $type = $node['elType'];
        $widget = $node['widgetType'] ?? '';
        $settings = $node['settings'];
        $dynamic = $settings['__dynamic__'] ?? array();
        $globals = $settings['__globals__'] ?? array();
        $definition = match ($type) {
            'container' => array('flex_direction' => 'direction'),
            'widget' => match ($widget) {
                'heading' => array('title' => 'plain'),
                'text-editor' => array('editor' => 'rich'),
                'image' => array('image' => 'media', 'caption' => 'plain'),
                'button' => array('text' => 'plain', 'link' => 'link'),
                default => array(),
            },
            default => array(),
        };
        if (!$protected && is_array($dynamic) && is_array($globals)) {
            foreach ($definition as $field => $format) {
                $value = $settings[$field] ?? null;
                if ($value === null || artexseo_elementor_bound_slot($field, $dynamic) || artexseo_elementor_bound_slot($field, $globals) ||
                    ($field === 'caption' && ($settings['caption_source'] ?? '') !== 'custom')) {
                    continue;
                }
                if ($format === 'media') {
                    $value = (int) ($value['id'] ?? 0);
                    if ($value <= 0 || !wp_attachment_is_image($value)) {
                        continue;
                    }
                } elseif ($format === 'link') {
                    $value = $value['url'] ?? '';
                    if (!is_string($value) || !artexseo_elementor_local_path($value)) {
                        continue;
                    }
                } elseif (!is_string($value) || strlen($value) > 3000) {
                    continue;
                }
                try {
                    $original = artexseo_elementor_value($format, $value);
                    if ($format === 'media' && $original['url'] !== ($settings[$field]['url'] ?? '')) {
                        continue;
                    }
                } catch (DomainException $protected_value) {
                    continue;
                }
                $slots[$id . ':' . $field] = array(
                    'node_id' => $id, 'kind' => $type === 'widget' ? $widget : $type,
                    'field' => $field, 'format' => $format, 'value' => $value, 'address' => $node_address,
                );
            }
        }
        if ($node['elements']) {
            artexseo_elementor_nodes($node['elements'], $node_address, $slots, $seen,
                $protected || !in_array($type, array('container', 'section', 'column'), true));
        }
    }
}

function artexseo_elementor_bound_slot(string $field, array $bindings): bool {
    foreach (array_keys($bindings) as $key) {
        if (!is_string($key) || $key === $field || str_starts_with($key, $field . '.') || str_starts_with($key, $field . '[')) {
            return true;
        }
    }
    return false;
}

function artexseo_elementor_local_path(string $value): bool {
    return $value !== '' && strlen($value) <= 256 && preg_match('#^/(?:[a-z0-9][a-z0-9_-]*/)*[a-z0-9_-]*$#D', $value);
}

function artexseo_elementor_value(string $format, mixed $value): mixed {
    if ($format === 'media') {
        if (!is_int($value) || $value <= 0 || !wp_attachment_is_image($value)) {
            throw new DomainException('elementor_asset_unavailable');
        }
        $url = wp_get_attachment_url($value);
        if (!is_string($url) || !str_starts_with($url, rtrim(home_url('/'), '/') . '/')) {
            throw new DomainException('elementor_asset_origin');
        }
        return array('id' => $value, 'url' => $url);
    }
    if (!is_string($value) || $value !== trim($value) || strlen($value) === 0 || strlen($value) > 3000 ||
        preg_match('/[\x00-\x08\x0b-\x1f\x7f]|\[[^\]]*\]/', $value)) {
        throw new DomainException('elementor_value_invalid');
    }
    switch ($format) {
    case 'plain':
        if (strpbrk($value, '<>') !== false) {
            throw new DomainException('elementor_plain_text');
        }
        break;
    case 'link':
        if (!artexseo_elementor_local_path($value)) {
            throw new DomainException('elementor_link_scope');
        }
        break;
    case 'direction':
        if (!in_array($value, array('row', 'column', 'row-reverse', 'column-reverse'), true)) {
            throw new DomainException('elementor_direction');
        }
        break;
    case 'rich':
        $allowed = array_fill_keys(array('p', 'br', 'em', 'strong', 'ul', 'ol', 'li'), array());
        $allowed['a'] = array('href' => true);
        if (wp_kses($value, $allowed) !== $value ||
            preg_match_all('/href="([^"]*)"/', $value, $matches) === false ||
            preg_match_all('/<a(?:\s|>)/i', $value) !== count($matches[1])) {
            throw new DomainException('elementor_rich_text');
        }
        foreach ($matches[1] as $href) {
            if (!artexseo_elementor_local_path($href)) {
                throw new DomainException('elementor_link_scope');
            }
        }
        break;
    default:
        throw new DomainException('elementor_format_unsupported');
    }
    return $value;
}

function artexseo_elementor_plan(array $current, array $patch): array {
    $snapshot = $current['snapshot'];
    if (!artexseo_bridge_keys($patch, array('contract_version', 'source_hash', 'changes')) ||
        $patch['contract_version'] !== ARTEXSEO_ELEMENTOR_EDITS || !is_string($patch['source_hash']) ||
        !hash_equals($snapshot['source_hash'], $patch['source_hash']) ||
        !is_array($patch['changes']) || !array_is_list($patch['changes']) ||
        !count($patch['changes']) || count($patch['changes']) > 24) {
        throw new DomainException('elementor_patch_conflict');
    }
    $next = $current['elements'];
    $edits = array();
    $inverse = array();
    foreach ($patch['changes'] as $edit) {
        if (!is_array($edit) || !artexseo_bridge_keys($edit, array('node_id', 'field', 'value')) ||
            !is_string($edit['node_id']) || !is_string($edit['field'])) {
            throw new DomainException('elementor_edit_invalid');
        }
        $key = $edit['node_id'] . ':' . $edit['field'];
        $slot = $current['slots'][$key] ?? null;
        if (!$slot || isset($edits[$key]) || $slot['value'] === $edit['value']) {
            throw new DomainException('elementor_slot_unavailable');
        }
        $value = artexseo_elementor_value($slot['format'], $edit['value']);
        $branch =& $next;
        foreach ($slot['address'] as $offset => $index) {
            if ($offset > 0) {
                $branch =& $branch['elements'];
            }
            $branch =& $branch[$index];
        }
        if ($slot['format'] === 'link') {
            $branch['settings'][$slot['field']]['url'] = $value;
        } elseif ($slot['format'] === 'media') {
            $branch['settings'][$slot['field']] = array_replace($branch['settings'][$slot['field']], $value);
        } else {
            $branch['settings'][$slot['field']] = $value;
        }
        unset($branch);
        $edits[$key] = $edit['value'];
        $inverse[] = array('node_id' => $edit['node_id'], 'field' => $edit['field'], 'value' => $slot['value']);
    }
    $target = artexseo_elementor_source($snapshot, $current['settings'], $next);
    return array('target_hash' => $target, 'patch_hash' => artexseo_elementor_hash($patch), 'elements' => $next,
        'rollback_patch' => array('contract_version' => ARTEXSEO_ELEMENTOR_EDITS, 'source_hash' => $target, 'changes' => $inverse));
}

// Called inside the Bridge's transactional reservation and receipt path. Any
// mismatch must roll back the caller's transaction. It must also purge the
// WordPress object cache after a rollback.
function artexseo_elementor_save_locked(mysqli $connection, int $id, array $patch, string $target): array {
    artexseo_elementor_lock_document($connection, $id);
    $current = artexseo_elementor_snapshot($id);
    $plan = artexseo_elementor_plan($current, $patch);
    if (!hash_equals($plan['target_hash'], $target)) {
        throw new DomainException('elementor_save_rejected');
    }
    return artexseo_elementor_save_native($current, $plan);
}

function artexseo_elementor_save_native(array $current, array $plan): array {
    $id = $current['snapshot']['object_id'];
    if (!$current['document']->save(array('elements' => $plan['elements']))) {
        throw new DomainException('elementor_save_rejected');
    }
    clean_post_cache($id);
    wp_cache_delete($id, 'post_meta');
    $reopened = artexseo_elementor_snapshot($id);
    if (!hash_equals($plan['target_hash'], $reopened['snapshot']['source_hash'])) {
        throw new DomainException('elementor_native_roundtrip_changed');
    }
    return $reopened['snapshot'];
}

function artexseo_elementor_lock_document(mysqli $connection, int $id): array {
    if (!current_user_can('edit_post', $id)) {
        throw new DomainException('elementor_document_authority');
    }
    $post = artexseo_elementor_lock_storage($connection, $id);
    if (!function_exists('wp_check_post_lock')) {
        require_once ABSPATH . 'wp-admin/includes/post.php';
    }
    if (wp_check_post_lock($id)) {
        throw new DomainException('elementor_document_locked');
    }
    return $post;
}

function artexseo_elementor_lock_storage(mysqli $connection, int $id): array {
    global $wpdb;
    if ($connection !== $wpdb->dbh) {
        throw new DomainException('elementor_document_storage');
    }
    $post = artexseo_bridge_row($connection, $wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d FOR UPDATE", $id));
    if (!$post) {
        throw new DomainException('elementor_document_absent');
    }
    $locked = artexseo_bridge_query($connection, $wpdb->prepare("SELECT meta_id FROM $wpdb->postmeta WHERE post_id=%d FOR UPDATE", $id));
    if ($locked instanceof mysqli_result) {
        $locked->free();
    }
    clean_post_cache($id);
    wp_cache_delete($id, 'post_meta');
    return $post;
}


function artexseo_elementor_deployment_enabled(): bool {
    return defined('ARTEXSEO_BRIDGE_ELEMENTOR_DEPLOYMENTS') && ARTEXSEO_BRIDGE_ELEMENTOR_DEPLOYMENTS === true &&
        defined('ELEMENTOR_VERSION') && ELEMENTOR_VERSION === ARTEXSEO_ELEMENTOR_VERSION &&
        did_action('elementor/loaded') && (bool) artexseo_release_managed_rules();
}

function artexseo_elementor_deployment_target(array $patch): array {
    $id = $patch['object_id'] ?? null;
    $type = $patch['object_type'] ?? null;
    $path = $patch['path'] ?? null;
    if (!is_int($id) || $id <= 0 || !in_array($type, array('post', 'page'), true) || !is_string($path) ||
        !artexseo_elementor_local_path($path) || ($patch['document_type'] ?? '') !== 'wp-' . $type ||
        !artexseo_release_managed_authorized(array('managed_update_rules' => artexseo_release_managed_rules()),
            $type, $path, false, true)) {
        throw new DomainException('elementor_deployment_scope');
    }
    return array('object_id' => $id, 'object_type' => $type, 'document_type' => 'wp-' . $type, 'path' => $path);
}

function artexseo_elementor_deployment_snapshot(array $target): array {
    if (!artexseo_elementor_deployment_enabled()) {
        throw new DomainException('elementor_deployment_disabled');
    }
    $target = artexseo_elementor_deployment_target($target);
    $current = artexseo_elementor_snapshot($target['object_id']);
    $snapshot = $current['snapshot'];
    if ($snapshot['object_type'] !== $target['object_type'] || $snapshot['document_type'] !== $target['document_type'] ||
        $snapshot['url'] !== rtrim(home_url('/'), '/') . $target['path']) {
        throw new DomainException('elementor_deployment_target_changed');
    }
    return $current;
}

function artexseo_elementor_read_document(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $identity = artexseo_release_identity_record();
    $secret = artexseo_bridge_secret();
    $nonce = $request->get_param('challenge');
    $id = (int) $request['id'];
    $kind = $request->get_param('kind');
    $path = $request->get_param('path');
    if (!in_array('elementor_document', $identity['template_deployment_adapters'] ?? array(), true) ||
        !in_array($kind, array('post', 'page'), true) || !is_string($path) || !artexseo_elementor_local_path($path) ||
        !artexseo_release_managed_authorized($identity, $kind, $path, false, true) ||
        !artexseo_inventory_valid_proof($nonce, $request->get_param('expires_ms'), $request->get_param('proof'), $identity, $secret,
            array(ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, 'elementor-read'), array($kind, $id, $path))) {
        return artexseo_bridge_error('elementor_document_permit', 403);
    }
    try {
        $current = artexseo_elementor_deployment_snapshot(array('object_id' => $id, 'object_type' => $kind,
            'document_type' => 'wp-' . $kind, 'path' => $path));
        return artexseo_inventory_signed($current['snapshot'], 'elementor-document', ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, $nonce, $identity, $secret);
    } catch (DomainException $error) {
        return artexseo_bridge_error($error->getMessage(), 409);
    } catch (Throwable $error) {
        return artexseo_bridge_error('elementor_document_unavailable', 503);
    }
}

function artexseo_elementor_preflight(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $identity = artexseo_release_identity_record();
    $secret = artexseo_bridge_secret();
    $packet = $request->get_json_params();
    $id = (int) $request['id'];
    if (!in_array('elementor_document', $identity['template_deployment_adapters'] ?? array(), true) ||
        !is_array($packet) || !artexseo_bridge_keys($packet, array('challenge', 'expires_ms', 'proof', 'patch')) ||
        !is_string($packet['patch']) || strlen($packet['patch']) > 512 * 1024 ||
        !artexseo_inventory_valid_proof($packet['challenge'], $packet['expires_ms'], $packet['proof'], $identity, $secret,
            array(ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, 'elementor-preflight'), array($id, hash('sha256', $packet['patch'])))) {
        return artexseo_bridge_error('elementor_preflight_permit', 403);
    }
    try {
        $patch = json_decode($packet['patch'], true, 32, JSON_THROW_ON_ERROR);
        if (!is_array($patch) || !artexseo_bridge_keys($patch, array('object_id', 'object_type', 'document_type', 'path', 'edits',
            'approved_attachment_ids')) || ($patch['object_id'] ?? null) !== $id) {
            throw new DomainException('elementor_deployment_patch_shape');
        }
        $target = artexseo_elementor_deployment_target($patch);
        $current = artexseo_elementor_deployment_snapshot($target);
        $plan = artexseo_elementor_plan($current, artexseo_elementor_approved_edits($patch));
        return artexseo_inventory_signed($target + array('contract_version' => ARTEXSEO_ELEMENTOR_PLAN,
            'source_hash' => $current['snapshot']['source_hash'], 'target_hash' => $plan['target_hash'],
            'patch_sha256' => hash('sha256', $packet['patch'])), 'elementor-plan',
            ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, $packet['challenge'], $identity, $secret);
    } catch (DomainException|JsonException $error) {
        return artexseo_bridge_error($error instanceof JsonException ? 'elementor_deployment_patch_shape' : $error->getMessage(), 409);
    } catch (Throwable $error) {
        return artexseo_bridge_error('elementor_preflight_unavailable', 503);
    }
}

add_action('rest_api_init', static function (): void {
    register_rest_route('artexseo/v3', '/template-deployments/elementor/(?P<id>[1-9][0-9]{0,18})', array(
        'methods' => 'GET', 'callback' => 'artexseo_elementor_read_document', 'permission_callback' => 'artexseo_release_auth',
    ));
    register_rest_route('artexseo/v3', '/template-deployments/elementor/(?P<id>[1-9][0-9]{0,18})/preflight', array(
        'methods' => 'POST', 'callback' => 'artexseo_elementor_preflight', 'permission_callback' => 'artexseo_release_auth',
    ));
});

function artexseo_elementor_deployment_apply(mysqli $db, array $wire, array $patch, ?array $parent): array {
    // Restore selects the exact parent target. Only the parent journal supplies inverse edits.
    $keys = array('object_id', 'object_type', 'document_type', 'path');
    if ($parent === null) {
        $keys = array_merge($keys, array('edits', 'approved_attachment_ids'));
    }
    if (!artexseo_bridge_keys($patch, $keys)) {
        throw new DomainException('elementor_deployment_patch_shape');
    }
    $target = artexseo_elementor_deployment_target($patch);
    $affected = $wire['evidence']['affected_routes'] ?? null;
    if (!is_array($affected) || !in_array($target['path'], $affected, true)) {
        throw new DomainException('elementor_deployment_unreviewed_route');
    }
    if (current_user_can('edit_post', $target['object_id'])) {
        return artexseo_elementor_deployment_save($db, $wire, $patch, $parent, $target);
    }
    if (!artexseo_release_auth() || !artexseo_elementor_deployment_enabled()) {
        throw new DomainException('elementor_document_authority');
    }
    // The signed deployment has already bound this object and its local
    // directory grant. Map only the native operation for this exact object, so
    // the application password retains its normal limited core REST access.
    $author = get_current_user_id();
    $native = static function (array $caps, string $cap, int $actor, array $args) use ($author, $target): array {
        if ($actor === $author && (int) ($args[0] ?? 0) === $target['object_id'] &&
            in_array($cap, array('edit_post', 'edit_page'), true) && !in_array('do_not_allow', $caps, true)) {
            return array('artexseo_update_managed_objects');
        }
        return $caps;
    };
    add_filter('map_meta_cap', $native, 100, 4);
    try {
        return artexseo_elementor_deployment_save($db, $wire, $patch, $parent, $target);
    } finally {
        remove_filter('map_meta_cap', $native, 100);
    }
}

function artexseo_elementor_deployment_save(mysqli $db, array $wire, array $patch, ?array $parent, array $target): array {
    $post = artexseo_elementor_lock_document($db, $target['object_id']);
    if ($post['post_type'] !== $target['object_type'] || artexseo_release_managed_path($db, $post, true) !== $target['path']) {
        throw new DomainException('elementor_deployment_target_changed');
    }
    $current = artexseo_elementor_deployment_snapshot($target);
    if ($current['snapshot']['source_hash'] !== $wire['base_version']) {
        throw new DomainException('elementor_deployment_source_changed');
    }
    if ($parent !== null) {
        $stored = $parent['private_restore'] ?? null;
        if (!is_array($stored) || !is_array($parent['target'] ?? null) ||
            artexseo_elementor_hash($parent['target']) !== artexseo_elementor_hash($target) ||
            ($parent['before_version'] ?? '') !== $wire['target_version'] ||
            ($parent['after_version'] ?? '') !== $wire['base_version'] ||
            !is_array($stored['rollback_patch'] ?? null) || ($stored['rollback_patch']['source_hash'] ?? '') !== $wire['base_version']) {
            throw new DomainException('elementor_deployment_parent_changed');
        }
        $edits = $stored['rollback_patch'];
    } else {
        $edits = artexseo_elementor_approved_edits($patch);
    }
    $plan = artexseo_elementor_plan($current, $edits);
    if ($plan['target_hash'] !== $wire['target_version']) {
        throw new DomainException('elementor_deployment_preview_changed');
    }
    $saved = artexseo_elementor_save_native($current, $plan);
    return array('target' => $target, 'before_version' => $wire['base_version'], 'after_version' => $saved['source_hash'],
        'private_restore' => array('rollback_patch' => $plan['rollback_patch']));
}

function artexseo_elementor_approved_edits(array $patch): array {
    $assets = $patch['approved_attachment_ids'];
    $edits = $patch['edits'];
    if (!is_array($assets) || !array_is_list($assets) || count($assets) > 24 ||
        !is_array($edits) || !is_array($edits['changes'] ?? null)) {
        throw new DomainException('elementor_deployment_assets');
    }
    foreach ($assets as $asset) {
        if (!is_int($asset) || $asset <= 0) {
            throw new DomainException('elementor_deployment_assets');
        }
    }
    foreach ($edits['changes'] as $change) {
        if (is_array($change) && ($change['field'] ?? '') === 'image' && !in_array($change['value'] ?? 0, $assets, true)) {
            throw new DomainException('elementor_deployment_asset_not_approved');
        }
    }
    return $edits;
}

function artexseo_elementor_deployment_after_commit(array $target): void {
    $id = (int) ($target['object_id'] ?? 0);
    if ($id > 0) {
        clean_post_cache($id);
        wp_cache_delete($id, 'post_meta');
    }
}

// Finish only the committed document's native CSS. This path never calls
// Document::save or modifies the approved element tree.
function artexseo_elementor_deployment_finish(mysqli $db, array $target, string $after_version): array {
    try {
        $target = artexseo_elementor_deployment_target($target);
        $id = $target['object_id'];
        $post = artexseo_elementor_lock_storage($db, $id);
        if ($post['post_type'] !== $target['object_type'] || artexseo_release_managed_path($db, $post, true) !== $target['path']) {
            return array('resource_state' => 'superseded', 'resource_reason' => 'elementor_document_path_changed');
        }
        $current = artexseo_elementor_deployment_snapshot($target);
        if ($current['snapshot']['source_hash'] !== $after_version) {
            return array('resource_state' => 'superseded', 'resource_reason' => 'elementor_document_version_changed');
        }
        $css = \Elementor\Core\Files\CSS\Post::create($id);
        $css->delete();
        $css->update();
        $status = $css->get_meta('status');
        $content = $css->get_content();
        if (($status === 'file' && is_readable($css->get_path()) && hash_file('sha256', $css->get_path()) === hash('sha256', $content)) ||
            ($status === 'inline' && $content !== '' && $css->get_meta('css') === $content) ||
            ($status === 'empty' && $content === '')) {
            return array('resource_state' => 'complete');
        }
    } catch (DomainException $error) {
        return array('resource_state' => 'pending', 'resource_reason' => $error->getMessage());
    } catch (Throwable $error) {
        return array('resource_state' => 'pending', 'resource_reason' => 'elementor_assets_unavailable');
    }
    return array('resource_state' => 'pending', 'resource_reason' => 'elementor_assets_unavailable');
}
