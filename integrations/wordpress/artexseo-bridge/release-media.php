<?php

defined('ABSPATH') || exit;

const ARTEXSEO_MEDIA_CONTRACT = 'WordPressMedia@1';
const ARTEXSEO_MEDIA_LIMIT = 1048576;

function artexseo_media_pending_table(): string {
    global $wpdb;
    return $wpdb->prefix . 'artexseo_media_pending';
}

function artexseo_media_opt_in(): bool {
    return defined('ARTEXSEO_BRIDGE_MEDIA_ENABLED') && ARTEXSEO_BRIDGE_MEDIA_ENABLED === true;
}

add_action('init', static function (): void {
    if (is_multisite() || !artexseo_media_opt_in() || get_option('artexseo_media_schema') === '1') {
        return;
    }
    global $wpdb;
    require_once ABSPATH . 'wp-admin/includes/upgrade.php';
    $table = artexseo_media_pending_table();
    dbDelta("CREATE TABLE $table (
        operation_id char(36) NOT NULL,
        PRIMARY KEY  (operation_id)
    ) ENGINE=InnoDB " . $wpdb->get_charset_collate() . ';');
    if ($wpdb->get_var($wpdb->prepare(
        'SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=%s', $table
    )) === 'InnoDB') {
        update_option('artexseo_media_schema', '1', true);
    }
}, 6);

function artexseo_media_enabled(): bool {
    return artexseo_media_opt_in() && current_user_can('artexseo_import_media') &&
        get_option('artexseo_media_schema') === '1' &&
        wp_image_editor_supports(array('mime_type' => 'image/webp'));
}

function artexseo_media_valid_url(string $url): bool {
    $origin = rtrim(home_url(), '/');
    return str_starts_with($url, $origin . '/') &&
        preg_match('#^/[A-Za-z0-9_/.-]+\.webp$#D', substr($url, strlen($origin))) === 1;
}

function artexseo_media_command(array $wire, array $identity, string $id): string {
    if (!artexseo_bridge_keys($wire, array('contract_version','media_operation_id','site_id','remote_site_identity',
        'connection_id','connection_revision','capability_version','task_id','approval_id','approval_version','path',
        'manifest_sha256','asset_id','asset_sha256','width','height','alt','data'), array('topic_admission_id')) ||
        $wire['contract_version'] !== ARTEXSEO_MEDIA_CONTRACT || $wire['media_operation_id'] !== $id ||
        $wire['site_id'] !== $identity['site_id'] || $wire['remote_site_identity'] !== $identity['remote_site_identity'] ||
        ($identity['media_contract'] ?? '') !== ARTEXSEO_MEDIA_CONTRACT || !$identity['actions'] ||
        $wire['capability_version'] !== $identity['capability_version'] || !artexseo_bridge_uuid($wire['connection_id']) ||
        !is_int($wire['connection_revision']) || $wire['connection_revision'] < 1 ||
        !artexseo_bridge_uuid($wire['task_id']) || !artexseo_bridge_uuid($wire['approval_id']) || $wire['approval_version'] !== 1 ||
        !is_string($wire['path']) ||
        (array_key_exists('topic_admission_id', $wire) && !artexseo_bridge_uuid($wire['topic_admission_id'])) ||
        !artexseo_release_path_authorized($wire['path'], 'create_reviewed_draft', $wire['topic_admission_id'] ?? null, $identity) ||
        !artexseo_bridge_hash($wire['manifest_sha256']) || !artexseo_bridge_hash($wire['asset_sha256']) ||
        !is_string($wire['asset_id']) || preg_match('/^[a-z0-9][a-z0-9_-]{0,63}$/D', $wire['asset_id']) !== 1 ||
        !is_string($wire['alt']) || preg_match('/^[^<>\p{Cc}]{0,125}$/uD', $wire['alt']) !== 1 ||
        !is_int($wire['width']) || $wire['width'] < 1 || $wire['width'] > 4096 ||
        !is_int($wire['height']) || $wire['height'] < 1 || $wire['height'] > 4096 ||
        !is_string($wire['data']) || strlen($wire['data']) > 4 * (int) ceil(ARTEXSEO_MEDIA_LIMIT / 3)) {
        throw new DomainException('media_scope');
    }
    $bytes = base64_decode($wire['data'], true);
    if (!is_string($bytes) || $bytes === '' || strlen($bytes) > ARTEXSEO_MEDIA_LIMIT ||
        base64_encode($bytes) !== $wire['data'] || !hash_equals($wire['asset_sha256'], hash('sha256', $bytes))) {
        throw new DomainException('media_bytes');
    }
    $details = @getimagesizefromstring($bytes);
    if ($details === false || $details[2] !== IMAGETYPE_WEBP ||
        $details[0] !== $wire['width'] || $details[1] !== $wire['height']) {
        throw new DomainException('media_bytes');
    }
    return $bytes;
}

function artexseo_media_file(string $id, string $bytes): array {
    $upload = wp_upload_dir();
    if ($upload['error'] || !is_dir($upload['basedir'])) {
        throw new RuntimeException('upload_storage');
    }
    $directory = $upload['basedir'] . '/artexseo';
    $path = $directory . '/' . $id . '.webp';
    $url = rtrim($upload['baseurl'], '/') . '/artexseo/' . $id . '.webp';
    if (!artexseo_media_valid_url($url) || !wp_mkdir_p($directory) ||
        is_link($directory) || is_link($path)) {
        throw new RuntimeException('upload_storage');
    }
    if (!is_file($path)) {
        $tmp = tempnam($directory, '.artexseo-');
        if (!is_string($tmp)) {
            throw new RuntimeException('upload_storage');
        }
        try {
            if (file_put_contents($tmp, $bytes) !== strlen($bytes) || !chmod($tmp, 0644) || !rename($tmp, $path)) {
                throw new RuntimeException('upload_storage');
            }
        } finally {
            if (is_file($tmp)) {
                unlink($tmp);
            }
        }
    }
    if (!artexseo_media_matches_file($path, strlen($bytes), hash('sha256', $bytes))) {
        throw new DomainException('media_file_conflict');
    }
    return array($path, $url);
}

function artexseo_media_matches_file(string $path, int $size, string $hash): bool {
    clearstatcache(true, $path);
    return is_file($path) && !is_link($path) && filesize($path) === $size &&
        hash_equals($hash, (string) hash_file('sha256', $path));
}

function artexseo_media_lock(string $id): string {
    return hash('sha256', DB_NAME . '/' . artexseo_media_pending_table() . '/' . $id);
}

// Metadata is processed only after attachment creation and the pending receipt
// commit. An interrupted image editor resumes on this same attachment ID.
function artexseo_media_finish(string $id): void {
    global $wpdb;
    if (!artexseo_media_opt_in() || get_option('artexseo_media_schema') !== '1') {
        return;
    }
    $lock = artexseo_media_lock($id);
    if ((int) $wpdb->get_var($wpdb->prepare('SELECT GET_LOCK(%s,0)', $lock)) !== 1) {
        return;
    }
    try {
        $table = artexseo_bridge_table();
        $pending = artexseo_media_pending_table();
        $raw = $wpdb->get_var($wpdb->prepare("SELECT r.result FROM $table r JOIN $pending p
            ON p.operation_id=r.execution_id WHERE r.execution_id=%s", $id));
        if (!is_string($raw) || $raw === '') {
            return;
        }
        $receipt = json_decode($raw, true, 24, JSON_THROW_ON_ERROR);
        $attachment = $receipt['attachment_id'];
        if ($receipt['contract_version'] !== ARTEXSEO_MEDIA_CONTRACT || $receipt['state'] !== 'pending') {
            return;
        }
        require_once ABSPATH . 'wp-admin/includes/image.php';
        wp_cache_delete($attachment, 'post_meta');
        clean_post_cache($attachment);
        $path = get_attached_file($attachment, true);
        if (!is_string($path) || basename($path) !== $id . '.webp' ||
            $receipt['source_url'] !== wp_get_attachment_url($attachment) ||
            !artexseo_media_matches_file($path, $receipt['byte_size'], $receipt['asset_sha256']) ||
            get_post_meta($attachment, '_wp_attachment_image_alt', true) !== $receipt['alt']) {
            return;
        }
        $metadata = wp_get_attachment_metadata($attachment, true);
        if (!is_array($metadata) || ($metadata['file'] ?? '') === '') {
            // Keep the approved original bytes as the core attachment. Let
            // WordPress generate its registered intermediate sizes normally.
            add_filter('big_image_size_threshold', '__return_false', PHP_INT_MAX);
            try {
                $metadata = wp_generate_attachment_metadata($attachment, $path);
                wp_update_attachment_metadata($attachment, $metadata);
            } finally {
                remove_filter('big_image_size_threshold', '__return_false', PHP_INT_MAX);
            }
        }
        if (!is_array($metadata) || ($metadata['width'] ?? 0) !== $receipt['width'] ||
            ($metadata['height'] ?? 0) !== $receipt['height'] || ($metadata['file'] ?? '') === '') {
            return;
        }
        // Native WP generation saves metadata after each size. Resume only
        // the missing sizes if the process stopped between size writes.
        $metadata = wp_update_image_subsizes($attachment);
        if (is_wp_error($metadata) || !is_array($metadata) || wp_get_missing_image_subsizes($attachment)) {
            return;
        }
        $sizes = array();
        foreach (($metadata['sizes'] ?? array()) as $name => $size) {
            $file = $size['file'] ?? '';
            if (!is_string($file) || $file === '' || basename($file) !== $file || !is_file(dirname($path) . '/' . $file)) {
                return;
            }
            $url = substr($receipt['source_url'], 0, strrpos($receipt['source_url'], '/') + 1) . $file;
            if (!artexseo_media_valid_url($url)) {
                return;
            }
            $sizes[$name] = array('width' => (int) $size['width'], 'height' => (int) $size['height'], 'source_url' => $url);
        }
        $receipt['sizes'] = (object) $sizes;
        $receipt['state'] = 'complete';
        $db = $wpdb->dbh;
        if (!$db->begin_transaction()) {
            throw new RuntimeException('storage');
        }
        try {
            artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET result=%s WHERE execution_id=%s", wp_json_encode($receipt), $id));
            artexseo_bridge_query($db, $wpdb->prepare("DELETE FROM $pending WHERE operation_id=%s", $id));
            if (!$db->commit()) {
                throw new RuntimeException('storage');
            }
        } catch (Throwable $error) {
            $db->rollback();
            throw $error;
        }
    } catch (Throwable $error) {
        error_log('ARTEXSEO WordPress media processing incomplete for ' . $id);
    } finally {
        $wpdb->get_var($wpdb->prepare('SELECT RELEASE_LOCK(%s)', $lock));
    }
}

add_action('artexseo_release_effects_tick', static function (): void {
    global $wpdb;
    if (!artexseo_media_opt_in() || get_option('artexseo_media_schema') !== '1') {
        return;
    }
    $table = artexseo_media_pending_table();
    $cursor = (string) get_option('artexseo_media_cursor', '');
    $ids = $wpdb->get_col($wpdb->prepare("SELECT operation_id FROM $table ORDER BY operation_id<=%s,operation_id LIMIT 8", $cursor));
    foreach ($ids as $id) {
        artexseo_media_finish($id);
    }
    if ($ids) {
        update_option('artexseo_media_cursor', end($ids), false);
    }
});

function artexseo_media_result(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $result = artexseo_bridge_result($request, ARTEXSEO_MEDIA_CONTRACT);
    if (!is_wp_error($result)) {
        $record = $result->get_data();
        if ($record['site_id'] !== artexseo_bridge_scope() || $record['remote_site_identity'] !== get_option('artexseo_bridge_identity')) {
            return artexseo_bridge_error('execution_absent', 404);
        }
        $record['sizes'] = (object) ($record['sizes'] ?? array());
        return artexseo_bridge_uncached($record);
    }
    return $result;
}

function artexseo_media_execute(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    if (strlen($request->get_body()) > 2 * 1024 * 1024) {
        return artexseo_bridge_error('payload_limit', 413);
    }
    $input = $request->get_json_params();
    if (!is_array($input) || !artexseo_bridge_keys($input, array('media_operation_id','fence','issued_ms','expires_ms','payload_sha256','payload','signature'))) {
        return artexseo_bridge_error('input', 400);
    }
    $id = $input['media_operation_id'];
    $issued = $input['issued_ms'];
    $expires = $input['expires_ms'];
    $wire = $input['payload'];
    $now = (int) floor(microtime(true) * 1000);
    $hash = is_string($wire) ? hash('sha256', $wire) : '';
    $site = artexseo_bridge_scope();
    $remote = get_option('artexseo_bridge_identity');
    $secret = artexseo_bridge_secret();
    if (!artexseo_bridge_uuid($id) || !artexseo_bridge_hash($input['fence']) || !artexseo_bridge_hash($input['signature']) ||
        $hash === '' || $input['payload_sha256'] !== $hash || $site === '' || !artexseo_bridge_uuid($remote) || $secret === '' ||
        !is_int($issued) || !is_int($expires) || $issued > $now + 2000 || $expires <= $now ||
        $expires <= $issued || $expires - $issued > 8000 ||
        !hash_equals(hash_hmac('sha256', implode("\n", array(ARTEXSEO_MEDIA_CONTRACT, $id, $site, $remote, $input['fence'],
            $issued, $expires, $hash)), $secret), $input['signature'])) {
        return artexseo_bridge_error('permit', 403);
    }
    $identity = artexseo_release_identity_record();
    if (($identity['media_contract'] ?? '') !== ARTEXSEO_MEDIA_CONTRACT || !artexseo_release_storage()) {
        return artexseo_bridge_error('media_scope', 403);
    }
    $lock = artexseo_media_lock($id);
    if ((int) $wpdb->get_var($wpdb->prepare('SELECT GET_LOCK(%s,0)', $lock)) !== 1) {
        return artexseo_bridge_error('media_busy', 503);
    }
    $db = $wpdb->dbh;
    try {
        $decoded = json_decode($wire, true, 24, JSON_THROW_ON_ERROR);
        if (!is_array($decoded)) {
            return artexseo_bridge_error('input', 400);
        }
        $bytes = artexseo_media_command($decoded, $identity, $id);
        $table = artexseo_bridge_table();
        $pending = artexseo_media_pending_table();
        $user = get_current_user_id();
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
            if (($prior['contract_version'] ?? '') !== ARTEXSEO_MEDIA_CONTRACT || $prior['site_id'] !== $site ||
                $prior['remote_site_identity'] !== $remote) {
                throw new DomainException('key_conflict');
            }
            $db->rollback();
        } else {
            list($path, $url) = artexseo_media_file($id, $bytes);
            $attachment = wp_insert_attachment(array(
                'post_author' => $user, 'post_title' => $decoded['asset_id'],
                'post_name' => 'artexseo-' . $id, 'post_mime_type' => 'image/webp', 'post_status' => 'inherit', 'guid' => $url,
            ), $path, 0, true, false);
            if (is_wp_error($attachment) || $attachment < 1 ||
                get_attached_file($attachment, true) !== $path ||
                !add_post_meta($attachment, '_wp_attachment_image_alt', wp_slash($decoded['alt']), true)) {
                throw new RuntimeException('upload_storage');
            }
            unset($decoded['data']);
            $receipt = array_merge($decoded, array('payload_hash' => $hash, 'attachment_id' => $attachment,
                'user_id' => $user, 'source_url' => $url, 'byte_size' => strlen($bytes), 'state' => 'pending'));
            artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET result=%s WHERE execution_id=%s", wp_json_encode($receipt), $id));
            artexseo_bridge_query($db, $wpdb->prepare("INSERT INTO $pending (operation_id) VALUES(%s)", $id));
            if ($expires <= (int) floor(microtime(true) * 1000)) {
                throw new DomainException('permit_expired');
            }
            if (!$db->commit()) {
                throw new RuntimeException('storage');
            }
        }
    } catch (Throwable $error) {
        try {
            $db->rollback();
        } catch (Throwable $ignored) {
        }
        $conflict = $error instanceof DomainException;
        return artexseo_bridge_error($conflict ? $error->getMessage() : 'storage', $conflict ? 409 : 503);
    } finally {
        $wpdb->get_var($wpdb->prepare('SELECT RELEASE_LOCK(%s)', $lock));
    }
    artexseo_media_finish($id);
    $request['id'] = $id;
    return artexseo_media_result($request);
}

add_action('rest_api_init', static function (): void {
    register_rest_route('artexseo/v3', '/media', array('methods' => 'POST',
        'callback' => 'artexseo_media_execute', 'permission_callback' => 'artexseo_release_auth'));
    register_rest_route('artexseo/v3', '/media/(?P<id>[0-9a-f-]{36})', array('methods' => 'GET',
        'callback' => 'artexseo_media_result', 'permission_callback' => 'artexseo_release_auth'));
});
