<?php

defined('ABSPATH') || exit;

const ARTEXSEO_BRIDGE_PAIRING_OPTION = 'artexseo_bridge_pairing';
const ARTEXSEO_BRIDGE_EXECUTOR_ROLE = 'artexseo_bridge_executor';

function artexseo_bridge_manual_config(): bool {
    return defined('ARTEXSEO_BRIDGE_SITE_ID') || defined('ARTEXSEO_PILOT_USER_ID') || defined('ARTEXSEO_BRIDGE_KEY');
}

function artexseo_bridge_site_id_valid(mixed $site): bool {
    return is_string($site) && preg_match('/^[a-z0-9][a-z0-9_-]{0,63}$/D', $site) === 1;
}

function artexseo_bridge_pairing_state(): array {
    $state = get_option(ARTEXSEO_BRIDGE_PAIRING_OPTION, array());
    return is_array($state) ? $state : array();
}

function artexseo_bridge_user_id(): int {
    if (artexseo_bridge_manual_config()) {
        return defined('ARTEXSEO_PILOT_USER_ID') ? (int) ARTEXSEO_PILOT_USER_ID : 0;
    }
    return (int) (artexseo_bridge_pairing_state()['user_id'] ?? 0);
}

function artexseo_bridge_pairing_origin(): string {
    $origin = rtrim(home_url(), '/');
    return preg_match('#^https://[a-z0-9.-]+$#D', $origin) && $origin === rtrim(site_url(), '/') ? $origin : '';
}

function artexseo_bridge_pairing_lock(callable $operation): mixed {
    global $wpdb;
    $lock = hash('sha256', DB_NAME . "\n" . $wpdb->options . "\n" . ARTEXSEO_BRIDGE_PAIRING_OPTION);
    if ((int) $wpdb->get_var($wpdb->prepare('SELECT GET_LOCK(%s,0)', $lock)) !== 1) {
        return artexseo_bridge_error('pairing_busy', 503);
    }
    try {
        return $operation();
    } finally {
        $wpdb->get_var($wpdb->prepare('SELECT RELEASE_LOCK(%s)', $lock));
    }
}

function artexseo_bridge_pairing_read(): array|WP_Error {
    global $wpdb;
    $raw = $wpdb->get_var($wpdb->prepare("SELECT option_value FROM $wpdb->options WHERE option_name=%s", ARTEXSEO_BRIDGE_PAIRING_OPTION));
    if ($wpdb->last_error !== '') {
        return artexseo_bridge_error('storage', 503);
    }
    $state = $raw === null ? array() : maybe_unserialize($raw);
    return is_array($state) ? array($raw, $state) : artexseo_bridge_error('pairing_state', 503);
}

function artexseo_bridge_pairing_save(?string $expected, array $state): bool {
    global $wpdb;
    $serialized = maybe_serialize($state);
    // Preserve the first binding even if requests share a persistent object cache.
    $query = $expected === null
        ? $wpdb->prepare("INSERT IGNORE INTO $wpdb->options (option_name,option_value,autoload) VALUES (%s,%s,'no')",
            ARTEXSEO_BRIDGE_PAIRING_OPTION, $serialized)
        : $wpdb->prepare("UPDATE $wpdb->options SET option_value=%s WHERE option_name=%s AND BINARY option_value=BINARY %s",
            $serialized, ARTEXSEO_BRIDGE_PAIRING_OPTION, $expected);
    if ($wpdb->query($query) !== 1) {
        return false;
    }
    wp_cache_delete(ARTEXSEO_BRIDGE_PAIRING_OPTION, 'options');
    wp_cache_delete('notoptions', 'options');
    return true;
}

function artexseo_bridge_prepare_pairing(): void {
    if (!artexseo_bridge_manual_config()) {
        artexseo_bridge_pairing_lock('artexseo_bridge_prepare_pairing_locked');
    }
}

function artexseo_bridge_prepare_pairing_locked(): array|WP_Error {
    $loaded = artexseo_bridge_pairing_read();
    if (is_wp_error($loaded) || $loaded[0] !== null) {
        return $loaded;
    }

    $identity = get_option('artexseo_bridge_identity', '');
    if (!artexseo_bridge_uuid($identity)) {
        return artexseo_bridge_error('identity', 403);
    }
    $caps = array('read' => true, 'edit_posts' => true);
    $role = get_role(ARTEXSEO_BRIDGE_EXECUTOR_ROLE) ?? add_role(ARTEXSEO_BRIDGE_EXECUTOR_ROLE, 'ARTEXSEO Bridge Executor', $caps);
    if (!$role || array_filter($role->capabilities) != $caps) {
        return artexseo_bridge_error('executor_role', 403);
    }
    $login = 'artexseo_bridge_' . str_replace('-', '', $identity);
    $user = get_user_by('login', $login);
    if (!$user) {
        $id = wp_insert_user(array('user_login' => $login, 'user_pass' => wp_generate_password(64, true, true),
            'role' => ARTEXSEO_BRIDGE_EXECUTOR_ROLE, 'display_name' => 'ARTEXSEO Bridge',
            'meta_input' => array('artexseo_bridge_installation' => $identity)));
        if (is_wp_error($id)) {
            return artexseo_bridge_error('executor_account', 503);
        }
        $user = get_user_by('id', $id);
    }
    if (!$user || get_user_meta($user->ID, 'artexseo_bridge_installation', true) !== $identity) {
        return artexseo_bridge_error('executor_account', 403);
    }
    $state = array('user_id' => (int) $user->ID, 'secret' => base64_encode(random_bytes(32)), 'site_id' => '');
    return artexseo_bridge_pairing_save(null, $state)
        ? array(maybe_serialize($state), $state)
        : artexseo_bridge_error('storage', 503);
}

function artexseo_bridge_pairing_password_valid(array $state, mixed $uuid): bool {
    return artexseo_bridge_uuid($uuid) && $uuid === ($state['password_uuid'] ?? '') &&
        (!empty($state['site_id']) || (int) ($state['expires_at'] ?? 0) >= time());
}

add_action('wp_authenticate_application_password_errors', static function (WP_Error $errors, WP_User $user, array $item): void {
    if (get_user_meta($user->ID, 'artexseo_bridge_installation', true) === '') {
        return;
    }
    // Automatic credentials also reach WordPress's own readback routes. A replaced or
    // expired credential must fail there as well as in Bridge, even during cleanup.
    $state = artexseo_bridge_pairing_state();
    if (artexseo_bridge_manual_config() || is_multisite() || !is_ssl() || (defined('XMLRPC_REQUEST') && XMLRPC_REQUEST) ||
        $user->ID !== ($state['user_id'] ?? 0) || !artexseo_bridge_pairing_password_valid($state, $item['uuid'] ?? '')) {
        $errors->add('artexseo_pairing_credential', 'ARTEXSEO Bridge credential is not active.', array('status' => 401));
    }
}, 10, 3);

add_action('application_password_did_authenticate', static function (WP_User $user, array $item): void {
    if (get_user_meta($user->ID, 'artexseo_bridge_installation', true) !== '') {
        $GLOBALS['artexseo_bridge_authenticated_password'] = array($user->ID, $item['uuid'] ?? '');
    }
}, 10, 2);

function artexseo_bridge_paired_password(bool $pairing, ?array $state = null): bool {
    $state ??= artexseo_bridge_pairing_state();
    $proof = $GLOBALS['artexseo_bridge_authenticated_password'] ?? array();
    return ($pairing || artexseo_bridge_site_id_valid($state['site_id'] ?? '')) &&
        ($proof[0] ?? 0) === ($state['user_id'] ?? 0) && artexseo_bridge_pairing_password_valid($state, $proof[1] ?? '');
}

add_filter('rest_pre_dispatch', static function (mixed $result, WP_REST_Server $server, WP_REST_Request $request): mixed {
    if (!isset($GLOBALS['artexseo_bridge_authenticated_password'])) {
        return $result;
    }
    if (!artexseo_bridge_paired_password(true)) {
        return artexseo_bridge_error('pairing_credential_scope', 403);
    }
    $route = $request->get_route();
    if ($route === '/artexseo/v3/pair') {
        return $result;
    }
    if (!artexseo_bridge_paired_password(false) ||
        (!in_array($request->get_method(), array('GET', 'HEAD', 'OPTIONS'), true) && !preg_match('#^/artexseo/v[123]/#', $route))) {
        return artexseo_bridge_error('pairing_credential_scope', 403);
    }
    return $result;
}, 10, 3);

function artexseo_bridge_issue_connection_code(int $generation): string|WP_Error {
    $origin = artexseo_bridge_pairing_origin();
    if (!is_ssl() || is_multisite() || artexseo_bridge_manual_config() || $origin === '' ||
        !wp_is_application_passwords_available()) {
        return artexseo_bridge_error('pairing_unavailable', 403);
    }
    return artexseo_bridge_pairing_lock(static function () use ($origin, $generation): string|WP_Error {
        $loaded = artexseo_bridge_prepare_pairing_locked();
        if (is_wp_error($loaded)) {
            return $loaded;
        }
        list($raw, $state) = $loaded;
        if (!empty($state['site_id'])) {
            return artexseo_bridge_error('pairing_already_bound', 409);
        }
        if ($generation !== ($state['generation'] ?? 0)) {
            return artexseo_bridge_error('pairing_generation', 409);
        }
        $identity = get_option('artexseo_bridge_identity', '');
        $user = get_user_by('id', (int) ($state['user_id'] ?? 0));
        if (!$user || !artexseo_bridge_uuid($identity) || !wp_is_application_passwords_available_for_user($user) ||
            get_user_meta($user->ID, 'artexseo_bridge_installation', true) !== $identity ||
            array_filter($user->allcaps) != array(ARTEXSEO_BRIDGE_EXECUTOR_ROLE => true, 'read' => true, 'edit_posts' => true)) {
            return artexseo_bridge_error('executor_account', 403);
        }
        if (!empty($state['password_uuid'])) {
            $deleted = WP_Application_Passwords::delete_application_password($user->ID, $state['password_uuid']);
            if (is_wp_error($deleted) && $deleted->get_error_code() !== 'application_password_not_found') {
                return artexseo_bridge_error('pairing_credential', 503);
            }
        }
        $issued = WP_Application_Passwords::create_new_application_password($user->ID, array('name' => 'ARTEXSEO Bridge'));
        if (is_wp_error($issued)) {
            return artexseo_bridge_error('pairing_credential', 503);
        }
        list($password, $item) = $issued;
        $state['generation'] = $generation + 1;
        $state['password_uuid'] = $item['uuid'];
        $state['expires_at'] = time() + 15 * MINUTE_IN_SECONDS;
        if (!artexseo_bridge_pairing_save($raw, $state)) {
            WP_Application_Passwords::delete_application_password($user->ID, $item['uuid']);
            return artexseo_bridge_error('storage', 503);
        }
        return rtrim(strtr(base64_encode(wp_json_encode(array('version' => 1, 'url' => $origin,
            'identity' => $identity, 'username' => $user->user_login, 'password' => $password, 'secret' => $state['secret']))), '+/', '-_'), '=');
    });
}

function artexseo_bridge_pair(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $packet = $request->get_json_params();
    if (!is_array($packet) || !artexseo_bridge_keys($packet, array('site_id', 'identity', 'issued_at', 'signature')) ||
        !artexseo_bridge_site_id_valid($packet['site_id']) || !artexseo_bridge_uuid($packet['identity']) ||
        !is_int($packet['issued_at']) || !artexseo_bridge_hash($packet['signature'])) {
        return artexseo_bridge_error('input', 400);
    }
    $origin = artexseo_bridge_pairing_origin();
    $identity = get_option('artexseo_bridge_identity', '');
    $now = time();
    $secret = artexseo_bridge_secret();
    if (!artexseo_bridge_authenticate(true) || $origin === '' || $identity !== $packet['identity'] || $secret === '' ||
        $packet['issued_at'] < $now - 300 || $packet['issued_at'] > $now + 300 ||
        !hash_equals(hash_hmac('sha256', implode("\n", array('artexseo-bridge/pair/1', $packet['site_id'],
            $identity, $origin, $packet['issued_at'])), $secret), $packet['signature'])) {
        return artexseo_bridge_error('pairing_signature', 403);
    }
    return artexseo_bridge_pairing_lock(static function () use ($packet, $identity, $secret): WP_REST_Response|WP_Error {
        $loaded = artexseo_bridge_pairing_read();
        if (is_wp_error($loaded)) {
            return $loaded;
        }
        list($raw, $state) = $loaded;
        if (!artexseo_bridge_paired_password(true, $state) || base64_encode($secret) !== ($state['secret'] ?? '') ||
            WP_Application_Passwords::get_user_application_password($state['user_id'], $state['password_uuid']) === null) {
            return artexseo_bridge_error('pairing_credential', 403);
        }
        if (!empty($state['site_id']) && $state['site_id'] !== $packet['site_id']) {
            return artexseo_bridge_error('pairing_other_site', 409);
        }
        if (empty($state['site_id'])) {
            $state['site_id'] = $packet['site_id'];
            if (!artexseo_bridge_pairing_save($raw, $state)) {
                return artexseo_bridge_error('storage', 503);
            }
        }
        return artexseo_bridge_uncached(array('site_id' => $packet['site_id'], 'remote_site_identity' => $identity));
    });
}

add_action('rest_api_init', static function (): void {
    register_rest_route('artexseo/v3', '/pair', array('methods' => 'POST', 'callback' => 'artexseo_bridge_pair',
        'permission_callback' => static fn(): bool => artexseo_bridge_authenticate(true)));
});
