<?php

defined('ABSPATH') || exit;

const ARTEXSEO_CREATE_ROUTES_CONTRACT = 'WordPressCreateRoutes@1';
const ARTEXSEO_TOPIC_ADMISSION_META = '_artexseo_topic_admission';

function artexseo_release_create_rules(string $permalink): array {
    if ($permalink === '' || !defined('ARTEXSEO_BRIDGE_CREATE_RULES') ||
        !is_array(ARTEXSEO_BRIDGE_CREATE_RULES) || !array_is_list(ARTEXSEO_BRIDGE_CREATE_RULES) ||
        count(ARTEXSEO_BRIDGE_CREATE_RULES) > 16) {
        return array();
    }
    $rules = array();
    foreach (ARTEXSEO_BRIDGE_CREATE_RULES as $rule) {
        if (!is_array($rule) || !artexseo_bridge_keys($rule, array('prefix'), array('slug_prefix')) ||
            !is_string($rule['prefix']) || strlen($rule['prefix']) > 159 || !str_ends_with($rule['prefix'], '/') ||
            ($rule['prefix'] !== '/' && !artexseo_release_path_format($rule['prefix']))) {
            return array();
        }
        $prefix = $rule['prefix'];
        $slug = array_key_exists('slug_prefix', $rule) ? $rule['slug_prefix'] : '';
        if (!is_string($slug) || strlen($slug) > 63 ||
            ($slug !== '' && preg_match('/^[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?$/D', $slug) !== 1)) {
            return array();
        }
        if ($permalink !== $prefix . '%postname%' && $permalink !== $prefix . '%postname%/') {
            continue;
        }
        $key = $prefix . '|' . $slug;
        if (isset($rules[$key])) {
            return array();
        }
        $rules[$key] = $slug === '' ? array('prefix' => $prefix) : array('prefix' => $prefix, 'slug_prefix' => $slug);
    }
    ksort($rules, SORT_STRING);
    return array_values($rules);
}

function artexseo_release_route_proof(array $identity): array {
    if (!isset($identity['create_rules'])) {
        return array();
    }
    $rules = array_map(static fn(array $rule): string => $rule['prefix'] . '|' . ($rule['slug_prefix'] ?? ''), $identity['create_rules']);
    return array(ARTEXSEO_CREATE_ROUTES_CONTRACT, $identity['create_permalink'], implode(',', $rules));
}

function artexseo_release_path_authorized(string $path, string $action, mixed $admission, array $identity): bool {
    if ($admission === null) {
        return artexseo_release_path($path);
    }
    if (!artexseo_bridge_uuid($admission) ||
        !in_array($action, array('create_reviewed_draft','publish_owned_draft'), true) ||
        !in_array($action, $identity['actions'], true)) {
        return false;
    }
    return artexseo_release_create_path($path, $identity);
}

function artexseo_release_create_path(string $path, array $identity): bool {
    if (!artexseo_release_path_format($path)) {
        return false;
    }
    $slug = basename(rtrim($path, '/'));
    if (str_replace('%postname%', $slug, $identity['create_permalink'] ?? '') !== $path) {
        return false;
    }
    foreach ($identity['create_rules'] ?? array() as $rule) {
        if (str_starts_with($path, $rule['prefix']) &&
            (!isset($rule['slug_prefix']) || str_starts_with($slug, $rule['slug_prefix'] . '-'))) {
            return true;
        }
    }
    return false;
}

function artexseo_release_slug_available(string $path, int $object): bool {
    $slug = basename(rtrim($path, '/'));
    return str_replace('%postname%', $slug, artexseo_release_permalink()) === $path &&
        sanitize_title($slug) === $slug && wp_unique_post_slug($slug, $object, 'publish', 'post', 0) === $slug;
}

function artexseo_release_create_target(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $identity = artexseo_release_identity_record();
    $site = $identity['site_id'];
    $remote = $identity['remote_site_identity'];
    $revision = $identity['capability_version'];
    $secret = artexseo_bridge_secret();
    $path = $request->get_param('path');
    $nonce = $request->get_param('challenge');
    $expires = $request->get_param('expires_ms');
    $proof = $request->get_param('proof');
    $now = (int) floor(microtime(true) * 1000);
    if ($site === '' || $secret === '' || !artexseo_bridge_uuid($remote) ||
        !is_string($path) || !artexseo_release_create_path($path, $identity) || !artexseo_bridge_uuid($nonce) ||
        !is_string($expires) || !ctype_digit($expires) || (int) $expires <= $now || (int) $expires > $now + 12000 ||
        !artexseo_bridge_hash($proof) || !hash_equals(hash_hmac('sha256', implode("\n", array(
            ARTEXSEO_CREATE_ROUTES_CONTRACT, 'target', $nonce, $expires, $site, $remote, $revision, $path
        )), $secret), $proof)) {
        return artexseo_bridge_error('permit', 403);
    }
    try {
        $slug = basename(rtrim($path, '/'));
        $occupied = !artexseo_release_slug_available($path, 0) || (bool) artexseo_bridge_row($wpdb->dbh,
            $wpdb->prepare("SELECT ID FROM $wpdb->posts WHERE post_name=%s LIMIT 1", $slug));
    } catch (Throwable $error) {
        return artexseo_bridge_error('storage', 503);
    }
    $claim = array(ARTEXSEO_CREATE_ROUTES_CONTRACT, 'target/result', $nonce, $site, $remote, $revision, $path, $occupied ? '1' : '0');
    return artexseo_bridge_uncached(array('path' => $path, 'occupied' => $occupied,
        'proof' => hash_hmac('sha256', implode("\n", $claim), $secret)));
}

// Readback can use the signed exact path after the creation rules change. This
// metadata is written with the new post in the same Bridge transaction.
function artexseo_release_read_admission(mysqli $db, int $object, string $site, string $remote, string $path, bool $lock): string {
    global $wpdb;
    $result = artexseo_bridge_query($db, $wpdb->prepare(
        "SELECT meta_value FROM $wpdb->postmeta WHERE post_id=%d AND meta_key=%s LIMIT 2" . ($lock ? ' FOR UPDATE' : ''),
        $object, ARTEXSEO_TOPIC_ADMISSION_META
    ));
    if (!$result instanceof mysqli_result) {
        throw new RuntimeException('storage');
    }
    $value = $result->num_rows === 1 ? (string) $result->fetch_assoc()['meta_value'] : '';
    $result->free();
    $scope = "$site\n$remote\n$path\n";
    $admission = str_starts_with($value, $scope) ? substr($value, strlen($scope)) : '';
    return artexseo_bridge_uuid($admission) ? $admission : '';
}

function artexseo_release_mark_admission(mysqli $db, int $object, string $path, array $grant): void {
    global $wpdb;
    $value = implode("\n", array($grant['site_id'], $grant['remote_site_identity'], $path, $grant['topic_admission_id']));
    artexseo_bridge_query($db, $wpdb->prepare(
        "INSERT INTO $wpdb->postmeta (post_id,meta_key,meta_value) VALUES(%d,%s,%s)", $object, ARTEXSEO_TOPIC_ADMISSION_META, $value
    ));
}
