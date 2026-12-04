<?php
/**
 * Plugin Name: ARTEXSEO Controlled Execution Bridge
 * Description: Site-bound signed draft operations and transactional execution receipts.
 * Version: 3.4.0
 * Requires at least: 6.6
 * Requires PHP: 8.1
 */

defined('ABSPATH') || exit;

function artexseo_bridge_table(): string {
    global $wpdb;
    return $wpdb->prefix . 'artexseo_executions';
}

function artexseo_bridge_activate(): void {
    global $wpdb;
    if (is_multisite()) {
        wp_die('The pilot bridge requires a single WordPress site.');
    }
    require_once ABSPATH . 'wp-admin/includes/upgrade.php';
    $table = artexseo_bridge_table();
    dbDelta("CREATE TABLE $table (
        execution_id char(36) NOT NULL,
        owner_id bigint unsigned NOT NULL,
        payload_hash char(64) NOT NULL,
        result longtext NOT NULL,
        PRIMARY KEY  (execution_id)
    ) ENGINE=InnoDB " . $wpdb->get_charset_collate() . ';');
    add_option('artexseo_bridge_identity', wp_generate_uuid4(), '', false);
    artexseo_bridge_prepare_pairing();
}
register_activation_hook(__FILE__, 'artexseo_bridge_activate');

function artexseo_bridge_error(string $code, int $status): WP_Error {
    return new WP_Error('artexseo_' . $code, 'ARTEXSEO controlled execution: ' . $code, array('status' => $status));
}

function artexseo_bridge_auth(): bool {
    return artexseo_bridge_authenticate(false);
}

function artexseo_bridge_authenticate(bool $pairing): bool {
    $manual = artexseo_bridge_manual_config();
    if (($pairing && $manual) || (!$manual && !artexseo_bridge_paired_password($pairing))) {
        return false;
    }
    return !is_multisite() && get_current_user_id() > 0 && get_current_user_id() === artexseo_bridge_user_id() &&
        did_action('application_password_did_authenticate') > 0 && is_ssl() &&
        current_user_can('read') && current_user_can('edit_posts') &&
        !current_user_can('publish_posts') && !current_user_can('edit_others_posts') &&
        !current_user_can('manage_options') && !current_user_can('unfiltered_html') &&
        !current_user_can('edit_published_posts') && !current_user_can('publish_pages') &&
        !current_user_can('edit_others_pages') && !current_user_can('edit_published_pages') &&
        !current_user_can('activate_plugins') && !current_user_can('install_plugins') &&
        !current_user_can('edit_plugins') && !current_user_can('edit_themes') &&
        !current_user_can('create_users');
}

function artexseo_bridge_secret(): string {
    $value = artexseo_bridge_manual_config()
        ? (defined('ARTEXSEO_BRIDGE_KEY') ? ARTEXSEO_BRIDGE_KEY : '')
        : (artexseo_bridge_pairing_state()['secret'] ?? '');
    $secret = is_string($value) ? base64_decode($value, true) : false;
    return is_string($secret) && strlen($secret) === 32 ? $secret : '';
}

function artexseo_bridge_storage(): bool {
    global $wpdb;
    $tables = array($wpdb->posts, $wpdb->postmeta, artexseo_bridge_table());
    $rows = $wpdb->get_col($wpdb->prepare(
        'SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME IN (%s,%s,%s)',
        ...$tables
    ));
    return $wpdb->dbh instanceof mysqli && mysqli_character_set_name($wpdb->dbh) === 'utf8mb4' &&
        count($rows) === count($tables) && array_unique(array_map('strtolower', $rows)) === array('innodb');
}

function artexseo_bridge_identity(): WP_REST_Response {
    $origin = rtrim(home_url(), '/');
    return artexseo_bridge_uncached(array(
        'origin' => $origin,
        'remote_site_identity' => get_option('artexseo_bridge_identity', ''),
        'wp_version' => get_bloginfo('version'),
        'user_id' => get_current_user_id(),
        'protocol' => 'artexseo-bridge/1',
        'draft_create' => false,
        'conditional_update' => false,
        'description_field' => '',
        'media_alt' => false,
    ));
}

function artexseo_bridge_result(WP_REST_Request $request, string $contract = 'WordPressWrite@1'): WP_REST_Response|WP_Error {
    global $wpdb;
    $table = artexseo_bridge_table();
    $record = $wpdb->get_var($wpdb->prepare("SELECT result FROM $table WHERE execution_id=%s AND owner_id=%d",
        $request['id'], get_current_user_id()));
    if ($wpdb->last_error !== '') {
        return artexseo_bridge_error('storage', 503);
    }
    if (!is_string($record) || $record === '') {
        return artexseo_bridge_error('execution_absent', 404);
    }
    $receipt = json_decode($record, true, 16);
    if (!is_array($receipt)) {
        return artexseo_bridge_error('storage', 503);
    }
    if (($receipt['contract_version'] ?? 'WordPressWrite@1') !== $contract) {
        return artexseo_bridge_error('execution_absent', 404);
    }
    return artexseo_bridge_uncached($receipt);
}

add_action('rest_api_init', static function (): void {
    register_rest_route('artexseo/v1', '/identity', array(
        'methods' => 'GET', 'callback' => 'artexseo_bridge_identity', 'permission_callback' => 'artexseo_bridge_auth',
    ));
    register_rest_route('artexseo/v1', '/executions/(?P<id>[0-9a-f-]{36})', array(
        'methods' => 'GET', 'callback' => 'artexseo_bridge_result', 'permission_callback' => 'artexseo_bridge_auth',
    ));
    register_rest_route('artexseo/v1', '/executions', array(
        'methods' => 'POST', 'callback' => 'artexseo_bridge_execute', 'permission_callback' => 'artexseo_bridge_auth',
    ));
    foreach (array(
        array('/identity', 'GET', 'artexseo_bridge_identity_v2'),
        array('/targets/(?P<id>[1-9][0-9]*)', 'GET', 'artexseo_bridge_target'),
        array('/executions/(?P<id>[0-9a-f-]{36})', 'GET', 'artexseo_bridge_result_v2'),
        array('/executions', 'POST', 'artexseo_bridge_execute_v2'),
    ) as list($route, $method, $callback)) {
        register_rest_route('artexseo/v2', $route, array(
            'methods' => $method, 'callback' => $callback, 'permission_callback' => 'artexseo_bridge_auth',
        ));
    }
});

function artexseo_bridge_query(mysqli $connection, string $query): mysqli_result|bool {
    global $wpdb;
    // Use the open native connection so a database disconnect cannot cause
    // wpdb to retry an individual statement outside the current transaction.
    $result = mysqli_query($connection, $wpdb->remove_placeholder_escape($query));
    if ($result === false) {
        throw new RuntimeException('storage');
    }
    return $result;
}

function artexseo_bridge_row(mysqli $connection, string $query): array {
    $result = artexseo_bridge_query($connection, $query);
    if (!$result instanceof mysqli_result) {
        throw new RuntimeException('storage');
    }
    $row = $result->fetch_assoc();
    $result->free();
    return $row ?? array();
}

function artexseo_bridge_insert_post(mysqli $db, string $title, string $content, int $user, string $kind, int $parent): int {
    global $wpdb;
    $table = $wpdb->posts;
    $local = current_time('mysql');
    $utc = gmdate('Y-m-d H:i:s');
    $status = $kind === 'revision' ? 'inherit' : 'draft';
    $slug = $parent > 0 ? $parent . '-revision-v1' : '';
    $sql = "INSERT INTO $table (post_author,post_date,post_date_gmt,post_content,post_title,post_excerpt,post_status,
        comment_status,ping_status,post_password,post_name,to_ping,pinged,post_modified,post_modified_gmt,
        post_content_filtered,post_parent,guid,menu_order,post_type,post_mime_type,comment_count)
        VALUES(%d,%s,%s,%s,%s,'',%s,'closed','closed','',%s,'','',%s,%s,'',%d,'',0,%s,'',0)";
    artexseo_bridge_query($db, $wpdb->prepare($sql, $user, $local, $utc, $content, $title, $status, $slug,
        $local, $utc, $parent, $kind));
    $id = (int) $db->insert_id;
    if ($id < 1) {
        throw new RuntimeException('storage');
    }
    artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET guid=%s WHERE ID=%d", home_url('/?p=' . $id), $id));
    return $id;
}

function artexseo_bridge_modified_gmt(array $row): string {
    // Match the REST edit-context representation for unpublished rows that
    // store only a local modification date.
    return $row['post_modified_gmt'] === '0000-00-00 00:00:00' ?
        gmdate('Y-m-d H:i:s', strtotime($row['post_modified']) - (int) ((float) get_option('gmt_offset') * HOUR_IN_SECONDS)) :
        $row['post_modified_gmt'];
}

function artexseo_bridge_version(array $row): string {
    return hash('sha256', implode("\n", array(artexseo_bridge_modified_gmt($row), $row['post_status'], $row['post_author'],
        hash('sha256', $row['post_title']), hash('sha256', $row['post_content']))));
}

function artexseo_bridge_post(mysqli $db, int $id): array {
    global $wpdb;
    return artexseo_bridge_row($db, $wpdb->prepare("SELECT ID,post_title,post_content,post_status,post_type,post_parent,
        post_author,post_modified,post_modified_gmt,post_name,post_password FROM $wpdb->posts WHERE ID=%d FOR UPDATE", $id));
}

function artexseo_bridge_apply(mysqli $db, array $plan, int $user): array {
    global $wpdb;
    foreach (($plan['link_targets'] ?? array()) as $destination) {
        $target = artexseo_bridge_post($db, $destination['remote_object_id']);
        if (!$target || $target['post_status'] !== 'publish' || $target['post_type'] !== $destination['remote_object_type'] ||
            $target['post_password'] !== '' ||
            !hash_equals(artexseo_bridge_target_version($target), $destination['remote_version'])) {
            throw new DomainException('target_changed');
        }
    }
    $id = $plan['remote_object_id'];
    if ($id === 0) {
        $id = artexseo_bridge_insert_post($db, $plan['after']['title'], $plan['after']['content'], $user, 'post', 0);
        $after = artexseo_bridge_post($db, $id);
        return array($id, 0, '', artexseo_bridge_version($after));
    }
    $row = artexseo_bridge_post($db, $id);
    $kind = $plan['remote_object_type'];
    $media = $kind === 'media';
    $beforeVersion = $row ? artexseo_bridge_version($row) : '';
    if (!$row || (int) $row['post_author'] !== $user ||
        ($media ? $row['post_type'] !== 'attachment' || $row['post_status'] !== 'inherit' :
            $row['post_type'] !== $kind || $row['post_status'] !== 'draft')) {
        throw new DomainException('object_scope_changed');
    }
    if (!hash_equals($beforeVersion, $plan['expected_version'])) {
        throw new DomainException('object_version_changed');
    }
    if ($media) {
        $parent = artexseo_bridge_post($db, (int) $row['post_parent']);
        if (!$parent || $parent['post_status'] !== 'draft' || (int) $parent['post_author'] !== $user ||
            (int) $row['post_parent'] !== $plan['remote_parent'] ||
            !hash_equals(artexseo_bridge_version($parent), $plan['remote_parent_version'])) {
            throw new DomainException('media_parent_changed');
        }
    }
    $assignments = array();
    foreach ($plan['after'] as $field => $value) {
        if ($field === 'title' || $field === 'content') {
            $column = $field === 'title' ? 'post_title' : 'post_content';
            if ($row[$column] !== $plan['before'][$field]) {
                throw new DomainException('field_changed');
            }
            $assignments[] = $wpdb->prepare("$column=%s", $value);
            continue;
        }
        if ($field !== 'alt') {
            throw new DomainException('unsupported');
        }
        $key = '_wp_attachment_image_alt';
        $results = artexseo_bridge_query($db, $wpdb->prepare(
            "SELECT meta_id,meta_key,meta_value FROM $wpdb->postmeta WHERE post_id=%d FOR UPDATE", $id));
        $matched = array_values(array_filter($results->fetch_all(MYSQLI_ASSOC), static fn($item) => $item['meta_key'] === $key));
        $results->free();
        if (count($matched) !== 1 || $matched[0]['meta_value'] !== $plan['before'][$field] || is_serialized($value)) {
            throw new DomainException('meta_changed');
        }
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->postmeta SET meta_value=%s WHERE meta_id=%d",
            $value, $matched[0]['meta_id']));
    }
    $local = current_time('mysql');
    $utc = gmdate('Y-m-d H:i:s');
    $hasRevision = count($assignments) > 0;
    $assignments[] = $wpdb->prepare('post_modified=%s,post_modified_gmt=%s', $local, $utc);
    artexseo_bridge_query($db, "UPDATE $wpdb->posts SET " . implode(',', $assignments) . ' WHERE ID=' . $id);
    $after = artexseo_bridge_post($db, $id);
    $revision = $hasRevision && wp_revisions_enabled((object) array('ID' => $id, 'post_type' => $kind)) ?
        artexseo_bridge_insert_post($db, $after['post_title'], $after['post_content'], $user, 'revision', $id) : 0;
    return array($id, $revision, $beforeVersion, artexseo_bridge_version($after));
}

function artexseo_bridge_uuid(mixed $value): bool {
    return is_string($value) && preg_match('/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/D', $value) === 1;
}

function artexseo_bridge_execute(): WP_Error {
    return artexseo_bridge_error('legacy_write_disabled', 403);
}

function artexseo_bridge_scope(): string {
    $site = artexseo_bridge_manual_config()
        ? (defined('ARTEXSEO_BRIDGE_SITE_ID') ? ARTEXSEO_BRIDGE_SITE_ID : '')
        : (artexseo_bridge_pairing_state()['site_id'] ?? '');
    return artexseo_bridge_site_id_valid($site) ? $site : '';
}

function artexseo_bridge_uncached(array $record, int $status = 200): WP_REST_Response {
    $response = new WP_REST_Response($record, $status);
    $response->header('Cache-Control', 'no-store, private');
    return $response;
}

function artexseo_bridge_identity_v2(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $site = artexseo_bridge_scope();
    $secret = artexseo_bridge_secret();
    $challenge = $request->get_param('challenge');
    $origin = rtrim(home_url(), '/');
    $id = get_option('artexseo_bridge_identity', '');
    if ($site === '' || $secret === '' || !artexseo_bridge_uuid($challenge) || !artexseo_bridge_uuid($id) ||
        !preg_match('#^https://[a-z0-9.-]+$#D', $origin) || $origin !== rtrim(site_url(), '/')) {
        return artexseo_bridge_error('identity', 403);
    }
    $record = array(
        'site_id' => $site, 'origin' => $origin, 'remote_site_identity' => $id, 'wp_version' => get_bloginfo('version'),
        'bridge_version' => '2.0.0', 'user_id' => get_current_user_id(), 'protocol' => 'artexseo-bridge/2',
        'conditional_update' => artexseo_bridge_storage(), 'page_draft_updates' => current_user_can('edit_pages'),
        'revisions' => post_type_supports('post', 'revisions') && wp_revisions_enabled((object) array('post_type' => 'post')),
        'media_alt' => artexseo_bridge_storage() && post_type_exists('attachment'), 'authenticated' => true,
    );
    $revision = hash('sha256', wp_json_encode($record));
    $record['capability_version'] = $revision;
    $record['proof'] = hash_hmac('sha256', implode("\n", array('artexseo-bridge/2', $challenge, $site, $origin, $id,
        $record['user_id'], $revision)), $secret);
    return artexseo_bridge_uncached($record);
}

function artexseo_bridge_target_version(array $row): string {
    return hash('sha256', implode("\n", array(artexseo_bridge_version($row), $row['post_type'],
        $row['post_name'], $row['post_parent'], $row['post_password'])));
}

function artexseo_bridge_target(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $id = (int) $request['id'];
    $row = $wpdb->get_row($wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d", $id), ARRAY_A);
    if (!$row || $row['post_status'] !== 'publish' || $row['post_password'] !== '' ||
        !in_array($row['post_type'], array('post', 'page'), true)) {
        return artexseo_bridge_error('target_absent', 404);
    }
    return artexseo_bridge_uncached(array('remote_object_id' => $id, 'remote_object_type' => $row['post_type'],
        'remote_version' => artexseo_bridge_target_version($row), 'url' => get_permalink($id)));
}

function artexseo_bridge_result_v2(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $response = artexseo_bridge_result($request, 'WordPressWrite@2');
    if (is_wp_error($response)) {
        return $response;
    }
    $record = $response->get_data();
    if (($record['site_id'] ?? '') !== artexseo_bridge_scope() ||
        ($record['remote_site_identity'] ?? '') !== get_option('artexseo_bridge_identity')) {
        return artexseo_bridge_error('execution_absent', 404);
    }
    return $response;
}

function artexseo_bridge_hash(mixed $value): bool {
    return is_string($value) && preg_match('/^[0-9a-f]{64}$/D', $value) === 1;
}

function artexseo_bridge_fields_hash(array $fields): string {
    ksort($fields, SORT_STRING);
    $data = '';
    foreach ($fields as $key => $value) {
        $data .= $key . "\0" . hash('sha256', $value) . "\n";
    }
    return hash('sha256', $data);
}

function artexseo_bridge_keys(array $input, array $required, array $optional = array()): bool {
    $keys = array_keys($input);
    return !array_diff($required, $keys) && !array_diff($keys, $required, $optional);
}

function artexseo_bridge_field_values(array $fields): bool {
    foreach ($fields as $key => $value) {
        if (!in_array($key, array('title', 'content', 'alt'), true) || !is_string($value) ||
            strlen($value) > 120000 || str_contains($value, "\0")) {
            return false;
        }
    }
    return true;
}

function artexseo_bridge_action(array $action, string $id, string $site, string $remote): array {
    $required = array('execution_id','approval_id','approval_version','action_id','site_id','remote_site_identity',
        'remote_object_type','remote_object_id','expected_before_hash','approved_after_hash','expected_remote_version',
        'payload_hash','idempotency_key','action_type','payload');
    if (!artexseo_bridge_keys($action, $required) || $action['execution_id'] !== $id || $action['site_id'] !== $site ||
        $action['remote_site_identity'] !== $remote || !artexseo_bridge_uuid($action['action_id']) ||
        !artexseo_bridge_uuid($action['approval_id']) || !is_int($action['approval_version']) || $action['approval_version'] < 2 ||
        !in_array($action['remote_object_type'], array('post','page','media'), true) ||
        !is_int($action['remote_object_id']) || $action['remote_object_id'] < 0 ||
        !artexseo_bridge_hash($action['payload_hash']) || !artexseo_bridge_hash($action['idempotency_key']) ||
        !is_string($action['payload']) || !hash_equals($action['payload_hash'], hash('sha256', $action['payload']))) {
        throw new DomainException('action_scope');
    }
    $change = json_decode($action['payload'], true, 16, JSON_THROW_ON_ERROR);
    if (!is_array($change) || !artexseo_bridge_keys($change, array('before','after'), array('link_targets'))) {
        throw new DomainException('action_scope');
    }
    foreach (array('before' => 'expected_before_hash', 'after' => 'approved_after_hash') as $key => $hash) {
        if (!is_array($change[$key]) || !artexseo_bridge_field_values($change[$key]) ||
            !artexseo_bridge_hash($action[$hash]) || !hash_equals($action[$hash], artexseo_bridge_fields_hash($change[$key]))) {
            throw new DomainException('field_digest');
        }
    }
    return $change;
}

function artexseo_bridge_aggregate(array $wire, string $id, string $site, string $remote): array {
    if (!artexseo_bridge_keys($wire, array('contract_version','actions','remote_parent','remote_parent_version'), array('restore_of')) ||
        $wire['contract_version'] !== 'WordPressWrite@2' || !is_array($wire['actions']) ||
        !array_is_list($wire['actions']) || count($wire['actions']) < 1 || count($wire['actions']) > 6 ||
        !is_int($wire['remote_parent']) || !is_string($wire['remote_parent_version'])) {
        throw new DomainException('scope');
    }
    $parent = $wire['restore_of'] ?? '';
    if ($parent !== '' && (!artexseo_bridge_uuid($parent) || $parent === $id)) {
        throw new DomainException('restore_scope');
    }
    $first = $wire['actions'][0];
    $plan = array('before' => array(), 'after' => array(), 'link_targets' => array());
    $receipts = array();
    $keys = array();
    foreach ($wire['actions'] as $action) {
        if (!is_array($action)) {
            throw new DomainException('action_scope');
        }
        $change = artexseo_bridge_action($action, $id, $site, $remote);
        foreach (array('approval_id','approval_version','remote_object_type','remote_object_id','expected_remote_version') as $key) {
            if ($action[$key] !== $first[$key]) {
                throw new DomainException('mixed_execution_scope');
            }
        }
        $type = $action['action_type'];
        $kind = $action['remote_object_type'];
        $fields = array_keys($change['after']);
        sort($fields);
        $before = array_keys($change['before']);
        sort($before);
        $targets = $change['link_targets'] ?? array();
        if (!is_array($targets) || !array_is_list($targets) || count($targets) > 1 ||
            isset($receipts[$action['action_id']]) || isset($keys[$action['idempotency_key']])) {
            throw new DomainException('action_scope');
        }
        $keys[$action['idempotency_key']] = true;
        $expected_fields = match ($type) {
            'create_body_draft' => array('content','title'),
            'update_title' => array('title'),
            'update_body_blocks', 'add_internal_links' => array('content'),
            'update_image_alt' => array('alt'),
            default => array(),
        };
        $create = $type === 'create_body_draft';
        if ($fields === array() || $fields !== $expected_fields ||
            ($create ? ($before !== array() || count($wire['actions']) !== 1 || $parent !== '' ||
                $kind !== 'post' || $action['remote_object_id'] !== 0 || $action['expected_remote_version'] !== '' ||
                $change['after']['title'] === '' || $change['after']['content'] === '') :
                ($before !== $fields || $action['remote_object_id'] < 1 ||
                !artexseo_bridge_hash($action['expected_remote_version']))) ||
            ($kind === 'media') !== ($type === 'update_image_alt') ||
            (($type === 'add_internal_links' && $parent === '') !== (count($targets) === 1))) {
            throw new DomainException('action_scope');
        }
        foreach ($targets as $target) {
            if (!is_array($target) || !artexseo_bridge_keys($target, array('remote_object_id','remote_object_type','remote_version')) ||
                !is_int($target['remote_object_id']) || $target['remote_object_id'] < 1 ||
                !in_array($target['remote_object_type'], array('post','page'), true) ||
                !artexseo_bridge_hash($target['remote_version'])) {
                throw new DomainException('link_scope');
            }
            $plan['link_targets'][] = $target;
        }
        foreach ($change['after'] as $field => $value) {
            if (isset($plan['after'][$field])) {
                if ($plan['after'][$field] !== $change['before'][$field]) {
                    throw new DomainException('action_order');
                }
            } elseif (!$create) {
                $plan['before'][$field] = $change['before'][$field];
            }
            if (($field === 'content' && wp_kses_post($value) !== $value) ||
                ($field !== 'content' && sanitize_text_field($value) !== $value)) {
                throw new DomainException('unsafe_content');
            }
            $plan['after'][$field] = $value;
        }
        $receipts[$action['action_id']] = array('action_id' => $action['action_id'], 'idempotency_key' => $action['idempotency_key'],
            'payload_hash' => $action['payload_hash'], 'before_hash' => $action['expected_before_hash'],
            'after_hash' => $action['approved_after_hash']);
    }
    $object = $first['remote_object_id'];
    $kind = $first['remote_object_type'];
    if (($object > 0 && !current_user_can('edit_post', $object)) ||
        ($kind === 'page' && !current_user_can('edit_pages')) ||
        ($kind === 'media' ? ($wire['remote_parent'] <= 0 || !artexseo_bridge_hash($wire['remote_parent_version']) ||
            !current_user_can('edit_post', $wire['remote_parent'])) :
            ($wire['remote_parent'] !== 0 || $wire['remote_parent_version'] !== ''))) {
        throw new DomainException('object_scope');
    }
    $plan['remote_object_id'] = $object;
    $plan['remote_object_type'] = $kind;
    $plan['remote_parent'] = $wire['remote_parent'];
    $plan['remote_parent_version'] = $wire['remote_parent_version'];
    $plan['expected_version'] = $first['expected_remote_version'];
    return array($plan, $first, array_values($receipts), $parent);
}

function artexseo_bridge_restore_permit(mysqli $db, string $parent, array $first, array $actions): void {
    global $wpdb;
    $table = artexseo_bridge_table();
    $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT result FROM $table WHERE execution_id=%s AND owner_id=%d FOR UPDATE",
        $parent, get_current_user_id()));
    $saved = json_decode($row['result'] ?? 'null', true, 24, JSON_THROW_ON_ERROR);
    if (!is_array($saved) || ($saved['contract_version'] ?? '') !== 'WordPressWrite@2' ||
        !empty($saved['restore_of']) || $saved['after_version'] !== $first['expected_remote_version'] ||
        count($saved['actions']) !== count($actions)) {
        throw new DomainException('restore_scope');
    }
    foreach (array('site_id','remote_site_identity','approval_id','approval_version','remote_object_type','remote_object_id') as $key) {
        if ($saved[$key] !== $first[$key]) {
            throw new DomainException('restore_scope');
        }
    }
    foreach (array_reverse($saved['actions']) as $index => $previous) {
        $action = $actions[$index];
        if ($action['action_id'] !== $previous['action_id'] || $action['before_hash'] !== $previous['after_hash'] ||
            $action['after_hash'] !== $previous['before_hash']) {
            throw new DomainException('restore_scope');
        }
    }
}

function artexseo_bridge_verify_fields(mysqli $db, int $id, array $expected): void {
    global $wpdb;
    $row = artexseo_bridge_post($db, $id);
    foreach ($expected as $field => $value) {
        $actual = match ($field) {
            'title' => $row['post_title'],
            'content' => $row['post_content'],
            'alt' => artexseo_bridge_row($db, $wpdb->prepare(
                "SELECT meta_value FROM $wpdb->postmeta WHERE post_id=%d AND meta_key='_wp_attachment_image_alt' FOR UPDATE",
                $id))['meta_value'] ?? null,
        };
        if ($actual !== $value) {
            throw new DomainException('after_digest');
        }
    }
}

function artexseo_bridge_execute_v2(WP_REST_Request $request): WP_REST_Response|WP_Error {
    if (!artexseo_bridge_manual_config() &&
        (!defined('ARTEXSEO_BRIDGE_RELEASE_ENABLED') || ARTEXSEO_BRIDGE_RELEASE_ENABLED !== true)) {
        return artexseo_bridge_error('write_disabled', 403);
    }
    global $wpdb;
    if (strlen($request->get_body()) > 2 * 1024 * 1024) {
        return artexseo_bridge_error('payload_limit', 413);
    }
    $envelope = $request->get_json_params();
    if (!is_array($envelope) || !artexseo_bridge_keys($envelope, array('execution_id','fencing_token','issued_ms',
        'expires_ms','payload_sha256','plan','signature'))) {
        return artexseo_bridge_error('input', 400);
    }
    $id = $envelope['execution_id'];
    $fence = $envelope['fencing_token'];
    $issued = $envelope['issued_ms'];
    $expires = $envelope['expires_ms'];
    $raw = $envelope['plan'];
    $hash = is_string($raw) ? hash('sha256', $raw) : '';
    $site = artexseo_bridge_scope();
    $remote = get_option('artexseo_bridge_identity', '');
    $secret = artexseo_bridge_secret();
    if (!artexseo_bridge_uuid($id) || !is_int($fence) || $fence < 1 || $fence > 5 || !is_int($issued) ||
        !is_int($expires) || !artexseo_bridge_hash($envelope['payload_sha256']) || $hash !== $envelope['payload_sha256'] ||
        !artexseo_bridge_hash($envelope['signature']) || $site === '' || !artexseo_bridge_uuid($remote) || $secret === '') {
        return artexseo_bridge_error('permit', 403);
    }
    $message = implode("\n", array('WordPressWrite@2', $id, $fence, $issued, $expires, $hash));
    if (!hash_equals(hash_hmac('sha256', $message, $secret), $envelope['signature'])) {
        return artexseo_bridge_error('permit', 403);
    }
    $now = (int) floor(microtime(true) * 1000);
    if ($issued > $now + 2000 || $expires <= $now || $expires <= $issued || $expires - $issued > 12000) {
        return artexseo_bridge_error('permit_expired', 409);
    }
    if (!artexseo_bridge_storage()) {
        return artexseo_bridge_error('storage', 503);
    }
    $db = $wpdb->dbh;
    $table = artexseo_bridge_table();
    $user = get_current_user_id();
    try {
        $wire = json_decode($raw, true, 24, JSON_THROW_ON_ERROR);
        if (!is_array($wire)) {
            return artexseo_bridge_error('input', 400);
        }
        artexseo_bridge_query($db, 'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ');
        if (!$db->begin_transaction()) {
            throw new RuntimeException('storage');
        }
        artexseo_bridge_query($db, $wpdb->prepare("INSERT INTO $table (execution_id,owner_id,payload_hash,result)
            VALUES(%s,%d,%s,'') ON DUPLICATE KEY UPDATE execution_id=execution_id", $id, $user, $hash));
        $claim = artexseo_bridge_row($db, $wpdb->prepare("SELECT owner_id,payload_hash,result FROM $table WHERE execution_id=%s FOR UPDATE", $id));
        if ((int) $claim['owner_id'] !== $user || !hash_equals($claim['payload_hash'], $hash)) {
            throw new DomainException('key_conflict');
        }
        if ($claim['result'] !== '') {
            $prior = json_decode($claim['result'], true, 24, JSON_THROW_ON_ERROR);
            if (($prior['contract_version'] ?? '') !== 'WordPressWrite@2' ||
                $prior['site_id'] !== $site || $prior['remote_site_identity'] !== $remote) {
                throw new DomainException('key_conflict');
            }
            $db->rollback();
            return artexseo_bridge_uncached($prior);
        }
        list($plan, $first, $actions, $parent) = artexseo_bridge_aggregate($wire, $id, $site, $remote);
        if ($parent !== '') {
            artexseo_bridge_restore_permit($db, $parent, $first, $actions);
        }
        if ($expires <= (int) floor(microtime(true) * 1000)) {
            throw new DomainException('permit_expired');
        }
        list($object, $revision, $before, $after) = artexseo_bridge_apply($db, $plan, $user);
        artexseo_bridge_verify_fields($db, $object, $plan['after']);
        $result = array(
            'contract_version' => 'WordPressWrite@2', 'execution_id' => $id, 'payload_hash' => $hash,
            'site_id' => $site, 'remote_site_identity' => $remote, 'approval_id' => $first['approval_id'],
            'approval_version' => $first['approval_version'], 'fencing_token' => $fence, 'actions' => $actions,
            'remote_object_type' => $plan['remote_object_type'], 'remote_object_id' => $object, 'remote_revision_id' => $revision,
            'before_version' => $before, 'after_version' => $after,
        );
        if ($parent !== '') {
            $result['restore_of'] = $parent;
        }
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET result=%s WHERE execution_id=%s", wp_json_encode($result), $id));
        if ($expires <= (int) floor(microtime(true) * 1000)) {
            throw new DomainException('permit_expired');
        }
        if (!$db->commit()) {
            throw new RuntimeException('storage');
        }
    } catch (Throwable $exception) {
        try {
            $db->rollback();
        } catch (Throwable $ignored) {
            // The connector checks the ledger after an ambiguous disconnect.
        }
        if ($exception instanceof JsonException) {
            return artexseo_bridge_error('input', 400);
        }
        $conflict = $exception instanceof DomainException;
        return artexseo_bridge_error($conflict ? $exception->getMessage() : 'storage', $conflict ? 409 : 503);
    }
    clean_post_cache($object);
    if ($revision > 0) {
        clean_post_cache($revision);
    }
    return artexseo_bridge_uncached($result, 201);
}

require_once __DIR__ . '/onboarding.php';
require_once __DIR__ . '/release.php';

if (function_exists('is_admin') && is_admin()) {
    require_once __DIR__ . '/admin.php';
    artexseo_bridge_register_admin(__FILE__);
}
