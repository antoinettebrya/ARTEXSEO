<?php

defined('ABSPATH') || exit;

require_once __DIR__ . '/release-effects.php';
require_once __DIR__ . '/release-body.php';
require_once __DIR__ . '/release-media.php';
require_once __DIR__ . '/release-rich-body.php';
require_once __DIR__ . '/release-create-routes.php';
require_once __DIR__ . '/release-managed.php';
require_once __DIR__ . '/release-seo-metadata.php';
require_once __DIR__ . '/release-managed-body.php';
require_once __DIR__ . '/release-template-sources.php';
require_once __DIR__ . '/release-template-probe.php';
require_once __DIR__ . '/release-block-template.php';
require_once __DIR__ . '/release-block-template-file.php';
require_once __DIR__ . '/release-block-template-source.php';
if (is_file(__DIR__ . '/release-elementor.php')) {
    require_once __DIR__ . '/release-elementor.php';
}
require_once __DIR__ . '/release-template-deploy.php';

const ARTEXSEO_PUBLISH_CONTRACT = 'WordPressPublish@1';
const ARTEXSEO_DRAFT_CONTRACT = 'WordPressDraft@1';

function artexseo_release_auth(): bool {
    if (!artexseo_bridge_auth()) {
        return false;
    }
    foreach (array('delete_posts', 'delete_published_posts', 'delete_others_posts', 'delete_pages',
        'edit_theme_options', 'switch_themes', 'update_plugins', 'delete_plugins', 'promote_users',
        'delete_users', 'edit_users', 'upload_files', 'unfiltered_upload') as $cap) {
        if (current_user_can($cap)) {
            return false;
        }
    }
    return true;
}

function artexseo_release_path_format(string $path): bool {
    return strlen($path) <= 161 && preg_match('#^/[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?(?:/[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?)*/?$#D', $path) === 1;
}

function artexseo_release_path(string $path): bool {
    return artexseo_release_path_format($path) && defined('ARTEXSEO_BRIDGE_RELEASE_PATHS') && is_array(ARTEXSEO_BRIDGE_RELEASE_PATHS) &&
        in_array($path, ARTEXSEO_BRIDGE_RELEASE_PATHS, true);
}

function artexseo_release_permalink(): string {
    $pattern = get_option('permalink_structure');
    return is_string($pattern) && preg_match('#^/(?:[a-z0-9]+(?:[a-z0-9-]*[a-z0-9])?/)*%postname%/?$#D', $pattern) === 1 ? $pattern : '';
}

function artexseo_release_actions(array $rules): array {
    $actions = array();
    $paths = defined('ARTEXSEO_BRIDGE_RELEASE_PATHS') ? ARTEXSEO_BRIDGE_RELEASE_PATHS : array();
    if (!defined('ARTEXSEO_BRIDGE_RELEASE_ENABLED') || ARTEXSEO_BRIDGE_RELEASE_ENABLED !== true ||
        !is_array($paths) || (!$paths && !$rules) || artexseo_release_permalink() === '' ||
        !artexseo_release_storage() || !post_type_supports('post', 'revisions') ||
        !wp_revisions_enabled((object) array('post_type' => 'post'))) {
        return $actions;
    }
    foreach ($paths as $path) {
        if (!is_string($path) || !artexseo_release_path($path)) {
            return array();
        }
    }
    if (current_user_can('artexseo_release_posts')) {
        $actions[] = 'create_reviewed_draft';
        $actions[] = 'publish_owned_draft';
    }
    if ($paths && current_user_can('artexseo_update_published_posts')) {
        $actions[] = 'update_published_post';
        if (defined('ARTEXSEO_BRIDGE_RELEASE_RESTORE') && ARTEXSEO_BRIDGE_RELEASE_RESTORE === true) {
            $actions[] = 'restore_release_update';
        }
    }
    return $actions;
}

function artexseo_release_identity_record(): array {
    $permalink = artexseo_release_permalink();
    $rules = artexseo_release_create_rules($permalink);
    $record = array(
        'site_id' => artexseo_bridge_scope(), 'origin' => rtrim(home_url(), '/'),
        'remote_site_identity' => get_option('artexseo_bridge_identity', ''), 'user_id' => get_current_user_id(),
        'actions' => artexseo_release_actions($rules), 'body_contract' => ARTEXSEO_BODY_CONTRACT,
    );
    if ($record['actions'] && artexseo_media_enabled()) {
        $record['media_contract'] = ARTEXSEO_MEDIA_CONTRACT;
    }
    if ($rules && in_array('create_reviewed_draft', $record['actions'], true)) {
        $record['create_permalink'] = $permalink;
        $record['create_rules'] = $rules;
    }
    if (artexseo_inventory_enabled()) {
        $record['inventory_contract'] = ARTEXSEO_INVENTORY_CONTRACT;
    }
    $managed = artexseo_release_managed_rules();
    if ($managed) {
        $record['managed_update_contract'] = ARTEXSEO_MANAGED_PUBLISH_CONTRACT;
        $record['managed_body_repair_contract'] = ARTEXSEO_MANAGED_BODY_REPAIR_CONTRACT;
        $record['managed_update_rules'] = $managed;
        if (!in_array('update_published_post', $record['actions'], true)) {
            $record['actions'][] = 'update_published_post';
        }
        if (defined('ARTEXSEO_BRIDGE_RELEASE_RESTORE') && ARTEXSEO_BRIDGE_RELEASE_RESTORE === true &&
            !in_array('restore_release_update', $record['actions'], true)) {
            $record['actions'][] = 'restore_release_update';
        }
    }
    $template = artexseo_template_discovery_capability();
    if ($template !== '' && current_user_can('artexseo_discover_templates')) {
        $record['template_discovery_contract'] = ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT;
        $record['template_capability_version'] = $template;
        $adapters = artexseo_template_deployment_adapters();
        if ($adapters) {
            $record['template_deployment_adapters'] = $adapters;
            $record['template_deployment_capability_version'] = hash('sha256', wp_json_encode(array($adapters, $template,
                artexseo_block_template_deployment_proof(), $record['managed_update_rules'] ?? array())));
        }
    }
    $record['capability_version'] = hash('sha256', wp_json_encode(array($record, get_bloginfo('version'),
        get_option('permalink_structure'), defined('ARTEXSEO_BRIDGE_RELEASE_PATHS') ? ARTEXSEO_BRIDGE_RELEASE_PATHS : array(), 3)));
    return $record;
}

function artexseo_release_identity(WP_REST_Request $request): WP_REST_Response|WP_Error {
    $identity = artexseo_release_identity_record();
    // Negotiate the additive evidence contract without changing the capability
    // fingerprint or the identity proof expected by an older ARTEX client.
    if ($request->get_param('template_batch_evidence') === '1' && !empty($identity['template_deployment_adapters'])) {
        $identity['template_batch_evidence_contract'] = ARTEXSEO_TEMPLATE_BATCH_EVIDENCE_CONTRACT;
        $capacity = artexseo_template_batch_route_limit();
        if ($request->get_param('template_batch_capacity') === '2' && $capacity > ARTEXSEO_TEMPLATE_MAX_BATCHED_ROUTES) {
            $identity['template_batch_evidence_contract'] = ARTEXSEO_TEMPLATE_LARGE_BATCH_EVIDENCE_CONTRACT;
            $identity['template_batch_route_limit'] = $capacity;
        }
    }
    if ($request->get_param('seo_metadata') === '1') {
        $identity += artexseo_release_seo_identity();
    }
    $challenge = $request->get_param('challenge');
    $secret = artexseo_bridge_secret();
    if ($identity['site_id'] === '' || $secret === '' || !artexseo_bridge_uuid($challenge) ||
        !artexseo_bridge_uuid($identity['remote_site_identity']) ||
        !preg_match('#^https://[a-z0-9.-]+$#D', $identity['origin']) || $identity['origin'] !== rtrim(site_url(), '/')) {
        return artexseo_bridge_error('identity', 403);
    }
    $proof = array(ARTEXSEO_PUBLISH_CONTRACT, $challenge, $identity['site_id'],
        $identity['origin'], $identity['remote_site_identity'], $identity['user_id'], $identity['capability_version'],
        implode(',', $identity['actions']));
    if (isset($identity['media_contract'])) {
        $proof[] = $identity['media_contract'];
    }
    $proof = array_merge($proof, artexseo_release_route_proof($identity), artexseo_release_managed_proof($identity),
        artexseo_template_proof($identity), artexseo_release_seo_proof($identity));
    $identity['proof'] = hash_hmac('sha256', implode("\n", $proof), $secret);
    return artexseo_bridge_uncached($identity);
}

function artexseo_release_path_matches(array $row, string $path): bool {
    $expected = str_replace('%postname%', $row['post_name'], artexseo_release_permalink());
    return $path === $expected && $row['post_type'] === 'post' && $row['post_password'] === '' && (int) $row['post_parent'] === 0;
}

function artexseo_release_fields(array $row, ?int $featured = null): array {
    $fields = array('title' => $row['post_title'], 'content' => $row['post_content'], 'status' => $row['post_status']);
    if ($featured !== null) {
        $fields['featured_media'] = $featured;
    }
    return $fields;
}

function artexseo_release_revision(mysqli $db, int $post, bool $lock): array {
    global $wpdb;
    $suffix = $lock ? ' FOR UPDATE' : '';
    return artexseo_bridge_row($db, $wpdb->prepare(
        "SELECT ID,post_title,post_content FROM $wpdb->posts
         WHERE post_parent=%d AND post_type='revision' ORDER BY ID DESC LIMIT 1" . $suffix, $post));
}

function artexseo_release_version(array $row, array $revision, ?int $featured = null): string {
    $version = artexseo_bridge_target_version($row) . "\n" . (int) ($revision['ID'] ?? 0);
    return hash('sha256', $featured === null ? $version : $version . "\n" . $featured);
}

function artexseo_release_object(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $site = artexseo_bridge_scope();
    $remote = get_option('artexseo_bridge_identity');
    $secret = artexseo_bridge_secret();
    $id = (int) $request['id'];
    $path = $request->get_param('path');
    $nonce = $request->get_param('challenge');
    $expires = $request->get_param('expires_ms');
    $proof = $request->get_param('proof');
    $media = $request->get_param('media');
    $seo = $request->get_param('seo_metadata');
    $contract = $seo === '1' ? ARTEXSEO_SEO_PUBLISH_CONTRACT : ARTEXSEO_PUBLISH_CONTRACT;
    $now = (int) floor(microtime(true) * 1000);
    if ($site === '' || !artexseo_bridge_uuid($remote) || $secret === '' || !is_string($path) ||
        !artexseo_release_path_format($path) || !artexseo_bridge_uuid($nonce) || !is_string($expires) ||
        !ctype_digit($expires) || (int) $expires <= $now || (int) $expires > $now + 12000 ||
        !in_array($media, array(null, '1'), true) || !in_array($seo, array(null, '1'), true) ||
        !artexseo_bridge_hash($proof) || !hash_equals(hash_hmac('sha256', implode("\n",
            array($contract, $media === '1' ? 'read-media' : 'read', $nonce, $expires, $site, $remote, $id, $path)), $secret), $proof)) {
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
        if (!$row || (int) $row['post_author'] !== get_current_user_id() ||
            !in_array($row['post_status'], array('draft','publish'), true) || !artexseo_release_path_matches($row, $path) ||
            (!artexseo_release_path($path) && artexseo_release_read_admission($db, $id, $site, $remote, $path, false) === '')) {
            $db->rollback();
            return artexseo_bridge_error('target_absent', 404);
        }
        $revision = artexseo_release_revision($db, $id, false);
        $featured = $media === '1' ? artexseo_release_featured($db, $id, false)[1] : null;
        $revision_featured = $featured !== null && $revision ? artexseo_release_featured($db, (int) $revision['ID'], false)[1] : null;
        $seo_fields = $seo_identity ? artexseo_release_seo_fields(artexseo_release_seo_rows($db, $id, false), $seo_identity) : array();
        if (!$db->commit()) {
            throw new RuntimeException('storage');
        }
        $fields = artexseo_release_fields($row, $featured);
        $revision_hash = $revision ? artexseo_bridge_fields_hash(artexseo_release_fields(
            $revision + array('post_status' => $fields['status']), $revision_featured
        )) : '';
        return artexseo_bridge_uncached(array(
            'remote_object_id' => $id, 'remote_object_type' => 'post', 'user_id' => get_current_user_id(),
            'modified_gmt' => str_replace(' ', 'T', artexseo_bridge_modified_gmt($row)),
            'remote_version' => artexseo_release_version($row, $revision, $featured), 'remote_revision_id' => (int) ($revision['ID'] ?? 0),
            'revision_fields_hash' => $revision_hash, 'fields' => $fields + $seo_fields,
            'url' => $row['post_status'] === 'publish' ? get_permalink(new WP_Post((object) $row)) : home_url($path),
        ));
    } catch (Throwable $error) {
        try {
            $db->rollback();
        } catch (Throwable $ignored) {
        }
        return $error instanceof DomainException ? artexseo_bridge_error($error->getMessage(), 409) : artexseo_bridge_error('storage', 503);
    }
}

function artexseo_release_result(WP_REST_Request $request): WP_REST_Response|WP_Error {
    foreach (artexseo_release_contracts() as $contract) {
        $result = artexseo_bridge_result($request, $contract);
        if (!is_wp_error($result)) {
            $record = $result->get_data();
            if ($record['site_id'] === artexseo_bridge_scope() && $record['remote_site_identity'] === get_option('artexseo_bridge_identity')) {
                return artexseo_release_effects_response($record);
            }
        } elseif (($result->get_error_data()['status'] ?? 0) !== 404) {
            return $result;
        }
    }
    return artexseo_bridge_error('execution_absent', 404);
}

function artexseo_release_valid_fields(array $fields, bool $structured, bool $media, bool $managed = false): bool {
    $keys = $media ? array('title','content','status','featured_media') : array('title','content','status');
    if (!artexseo_bridge_keys($fields, $keys) || $media && (!is_int($fields['featured_media']) || $fields['featured_media'] < 0) ||
        !is_string($fields['title']) || strlen($fields['title']) > 1024 || str_contains($fields['title'], "\x00") ||
        (!$managed && ($fields['title'] === '' || preg_match('/[<>\[\]\x00-\x1f]/', $fields['title']))) ||
        !is_string($fields['content']) || strlen($fields['content']) > 120000 || $fields['content'] === '') {
        return false;
    }
    return $structured || artexseo_release_plain_body($fields['content']);
}

function artexseo_release_command(array $wire, array $identity, string $id, int $issued, int $expires): array {
    $structured = array_key_exists('body', $wire);
    $seo = ($wire['contract_version'] ?? '') === ARTEXSEO_SEO_PUBLISH_CONTRACT;
    $media = artexseo_release_has_media($wire);
    $optional = array('parent_operation_id','body','media');
    if ($seo) {
        $optional[] = 'seo_original_head';
    }
    if (!artexseo_bridge_keys($wire, array('contract_version','grant','path','fields'), $optional) ||
        !is_array($wire['grant']) || !is_array($wire['fields']) || !is_string($wire['path']) ||
        $media !== array_key_exists('media', $wire)) {
        throw new DomainException('release_scope');
    }
    $managed = ($wire['contract_version'] ?? '') === ARTEXSEO_MANAGED_PUBLISH_CONTRACT ||
        ($seo && array_key_exists('page_update_admission_id', $wire['grant']));
    $update = in_array($wire['grant']['allowed_action'] ?? '', array('update_published_post','restore_release_update'), true);
    $base_fields = $wire['fields'];
    if ($seo) {
        if (!artexseo_release_seo_allowed(artexseo_release_seo_identity(), $wire['fields'])) {
            throw new DomainException('seo_adapter_changed');
        }
        if ($update !== array_key_exists('seo_original_head', $wire) || ($managed && $media)) {
            throw new DomainException('seo_head_scope');
        }
        if ($update) {
            artexseo_release_seo_head($wire['seo_original_head']);
        }
        unset($base_fields['seo_adapter'], $base_fields['seo_adapter_version']);
        foreach (ARTEXSEO_SEO_META_KEYS as $field => $key) {
            if (array_key_exists($field, $base_fields) && !artexseo_release_seo_text($field, $base_fields[$field])) {
                throw new DomainException('seo_field_scope');
            }
            unset($base_fields[$field]);
        }
    }
    if (!artexseo_release_valid_fields($base_fields, $structured || ($seo && $update), $media || $managed, $managed)) {
        throw new DomainException('release_scope');
    }
    if ($media) {
        $extension = $wire['media'];
        if (($identity['media_contract'] ?? '') !== ARTEXSEO_MEDIA_CONTRACT || !$structured ||
            !is_array($extension) || !artexseo_bridge_keys($extension, array('manifest_sha256','media_operation_ids')) ||
            !artexseo_bridge_hash($extension['manifest_sha256']) || !is_array($extension['media_operation_ids']) ||
            !array_is_list($extension['media_operation_ids']) || count($extension['media_operation_ids']) > 8) {
            throw new DomainException('media_manifest');
        }
        $seen = array();
        foreach ($extension['media_operation_ids'] as $operation) {
            if (!artexseo_bridge_uuid($operation) || isset($seen[$operation])) {
                throw new DomainException('media_manifest');
            }
            $seen[$operation] = true;
        }
    }
    $grant = $wire['grant'];
    if (!artexseo_bridge_keys($grant, array('release_id','contract_version','approval_id','approval_version','site_id','task_id',
        'proposal_id','proposal_revision','policy_id','policy_revision','content_hash','source_hash','qa_hash',
        'remote_site_identity','connection_id','connection_revision','capability_version','remote_object_type','remote_object_id',
        'remote_object_revision','expected_before_hash','expected_after_hash','allowed_action','idempotency_key',
        'issued_at','expires_at','revoked_at'), array('topic_admission_id','page_update_admission_id'))) {
        throw new DomainException('release_scope');
    }
    foreach (array('approval_id','task_id','proposal_id','policy_id','connection_id') as $field) {
        if (!artexseo_bridge_uuid($grant[$field])) {
            throw new DomainException('release_scope');
        }
    }
    foreach (array('content_hash','source_hash','qa_hash','expected_before_hash','expected_after_hash') as $field) {
        if (!artexseo_bridge_hash($grant[$field])) {
            throw new DomainException('release_scope');
        }
    }
    $action = $grant['allowed_action'];
    if (!is_string($action) || $managed !== array_key_exists('page_update_admission_id', $grant) ||
        ($managed ? ((!$seo && !$structured) || !artexseo_bridge_uuid($grant['page_update_admission_id']) || array_key_exists('topic_admission_id', $grant) ||
            !in_array($action, array('update_published_post','restore_release_update'), true) ||
            !artexseo_release_managed_authorized($identity, $grant['remote_object_type'], $wire['path'])) :
            ((array_key_exists('topic_admission_id', $grant) && !artexseo_bridge_uuid($grant['topic_admission_id'])) ||
            !in_array($action, artexseo_release_actions($identity['create_rules'] ?? array()), true) ||
            !artexseo_release_path_authorized($wire['path'], $action, $grant['topic_admission_id'] ?? null, $identity)))) {
        throw new DomainException('release_scope');
    }
    $body_contracts = $managed ? array_filter(array(ARTEXSEO_MANAGED_BODY_CONTRACT, $identity['managed_body_repair_contract'] ?? null)) :
        array($media ? ARTEXSEO_MEDIA_BODY_CONTRACT : ARTEXSEO_BODY_CONTRACT);
    if ($structured && (!is_array($wire['body']) || !artexseo_bridge_keys($wire['body'], array('contract_version','source_content_sha256')) ||
        !in_array($wire['body']['contract_version'], $body_contracts, true) ||
        !artexseo_bridge_hash($wire['body']['source_content_sha256']) ||
        !$media && !in_array($action, array('update_published_post','restore_release_update'), true))) {
        throw new DomainException('release_scope');
    }
    $stage = $action === 'create_reviewed_draft';
    $parent = $wire['parent_operation_id'] ?? '';
    $grantIssued = is_string($grant['issued_at']) ? strtotime($grant['issued_at']) : false;
    $grantExpires = is_string($grant['expires_at']) ? strtotime($grant['expires_at']) : false;
    $contract = $seo ? ARTEXSEO_SEO_PUBLISH_CONTRACT : ($managed ? ARTEXSEO_MANAGED_PUBLISH_CONTRACT :
        ($media ? ($stage ? ARTEXSEO_MEDIA_DRAFT_CONTRACT : ARTEXSEO_MEDIA_PUBLISH_CONTRACT) :
            ($stage ? ARTEXSEO_DRAFT_CONTRACT : ARTEXSEO_PUBLISH_CONTRACT)));
    if ($wire['contract_version'] !== $contract ||
        $grant['contract_version'] !== ($stage ? 'AutonomousDraftPermit@1' : 'AutonomousRelease@1') ||
        $grant['release_id'] !== $id || $grant['idempotency_key'] !== hash('sha256', $id) || $grant['revoked_at'] !== null ||
        $grant['site_id'] !== $identity['site_id'] || $grant['remote_site_identity'] !== $identity['remote_site_identity'] ||
        $grant['capability_version'] !== $identity['capability_version'] || !in_array($action, $identity['actions'], true) ||
        ($managed ? !in_array($grant['remote_object_type'], array('post','page'), true) : $grant['remote_object_type'] !== 'post') || $grant['approval_version'] !== 1 ||
        !is_int($grant['proposal_revision']) || $grant['proposal_revision'] < 1 || $grant['proposal_revision'] > 4 ||
        !is_int($grant['policy_revision']) || $grant['policy_revision'] < 1 ||
        !is_int($grant['connection_revision']) || $grant['connection_revision'] < 1 ||
        !is_int($grant['remote_object_id']) || ($stage ? $grant['remote_object_id'] !== 0 : $grant['remote_object_id'] < 1) ||
        ($stage ? $grant['remote_object_revision'] !== '' : !artexseo_bridge_hash($grant['remote_object_revision'])) ||
        $wire['fields']['status'] !== ($stage ? 'draft' : 'publish') ||
        !hash_equals($grant['expected_after_hash'], artexseo_bridge_fields_hash($wire['fields'])) ||
        (in_array($action, array('publish_owned_draft','restore_release_update'), true) ? !artexseo_bridge_uuid($parent) : $parent !== '') ||
        ($stage && $grant['expected_before_hash'] !== artexseo_bridge_fields_hash(array())) ||
        $grantIssued === false || $grantExpires === false || $grantExpires <= $grantIssued ||
        $grantExpires - $grantIssued > 300 || $grantIssued > intdiv($issued, 1000) || $grantExpires * 1000 < $expires) {
        throw new DomainException('release_scope');
    }
    return $grant;
}

function artexseo_release_parent(mysqli $db, string $id, array $grant, string $action, string $path): array {
    global $wpdb;
    $table = artexseo_bridge_table();
    $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT owner_id,result FROM $table WHERE execution_id=%s FOR UPDATE", $id));
    $record = $row ? json_decode($row['result'], true, 24, JSON_THROW_ON_ERROR) : array();
    if (!$record || !in_array(($record['contract_version'] ?? ''), artexseo_release_contracts(), true) ||
        (int) $row['owner_id'] !== get_current_user_id() ||
        $record['allowed_action'] !== $action || $record['site_id'] !== $grant['site_id'] ||
        $record['remote_site_identity'] !== $grant['remote_site_identity'] || $record['remote_object_id'] !== $grant['remote_object_id'] ||
        $record['remote_version'] !== $grant['remote_object_revision'] || $record['after_hash'] !== $grant['expected_before_hash'] ||
        $record['approval_id'] !== $grant['approval_id'] || $record['connection_id'] !== $grant['connection_id'] ||
        $record['connection_revision'] !== $grant['connection_revision'] || $record['policy_id'] !== $grant['policy_id'] ||
        $record['policy_revision'] !== $grant['policy_revision'] || $record['capability_version'] !== $grant['capability_version'] ||
        $record['task_id'] !== $grant['task_id'] || $record['proposal_id'] !== $grant['proposal_id'] ||
        $record['proposal_revision'] !== $grant['proposal_revision'] || $record['content_hash'] !== $grant['content_hash'] ||
        $record['source_hash'] !== $grant['source_hash'] || $record['qa_hash'] !== $grant['qa_hash'] ||
        ($record['topic_admission_id'] ?? '') !== ($grant['topic_admission_id'] ?? '') ||
        ($record['page_update_admission_id'] ?? '') !== ($grant['page_update_admission_id'] ?? '') ||
        (isset($grant['page_update_admission_id']) && ($record['remote_object_type'] ?? '') !== $grant['remote_object_type']) ||
        ((isset($grant['topic_admission_id']) || isset($grant['page_update_admission_id'])) && ($record['path'] ?? '') !== $path)) {
        throw new DomainException('parent_changed');
    }
    return $record;
}

function artexseo_release_apply(mysqli $db, array $wire, array $grant, array $identity, int $expires): array {
    global $wpdb;
    $user = get_current_user_id();
    $fields = $wire['fields'];
    $action = $grant['allowed_action'];
    $path = $wire['path'];
    $slug = basename(rtrim($path, '/'));
    $object = $grant['remote_object_id'];
    $revision = 0;
    $before = array();
    $seo = $wire['contract_version'] === ARTEXSEO_SEO_PUBLISH_CONTRACT;
    $seo_identity = $seo ? artexseo_release_seo_lock_adapter($db, $fields) : array();
    $original_seo = array();
    $media = artexseo_release_has_media($wire);
    $managed = $wire['contract_version'] === ARTEXSEO_MANAGED_PUBLISH_CONTRACT ||
        ($seo && isset($grant['page_update_admission_id']));
    $featured = $media || $managed ? $fields['featured_media'] : null;
    $assets = $media && $action !== 'restore_release_update' ? artexseo_release_media_assets($db, $wire, $grant) : array();
    if ($action === 'create_reviewed_draft' || $action === 'publish_owned_draft') {
        $collision = artexseo_bridge_row($db, $wpdb->prepare("SELECT ID FROM $wpdb->posts
            WHERE post_name=%s AND ID<>%d LIMIT 1 FOR UPDATE", $slug, $object));
        if ($collision) {
            throw new DomainException('path_conflict');
        }
    }
    if ($expires <= (int) floor(microtime(true) * 1000)) {
        throw new DomainException('permit_expired');
    }
    if ($action === 'create_reviewed_draft') {
        if ($seo) {
            artexseo_release_seo_changed($fields, $original_seo, $seo_identity);
        }
        if ($media) {
            artexseo_release_check_rich_body($wire, '', $assets, 0);
        }
        $object = artexseo_bridge_insert_post($db, $fields['title'], $fields['content'], $user, 'post', 0);
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->posts SET post_name=%s WHERE ID=%d", $slug, $object));
        if (isset($grant['topic_admission_id'])) {
            artexseo_release_mark_admission($db, $object, $path, $grant);
        }
        artexseo_release_default_category($db, $object);
        if ($media) {
            artexseo_release_set_featured($db, $object, 0, $featured);
        }
    } else {
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d FOR UPDATE", $object));
        $before = $row;
        $latest = artexseo_release_revision($db, $object, true);
        list($meta_id, $old_featured) = $media || $managed ? artexseo_release_featured($db, $object, true) : array(0, null);
        $original_seo = $seo && $row ? artexseo_release_seo_rows($db, $object, true) : array();
        $current_seo = $seo ? artexseo_release_seo_fields($original_seo, $seo_identity) : array();
        $seo_changed = $seo && artexseo_release_seo_changed($fields, $original_seo, $seo_identity);
        $before_status = $action === 'publish_owned_draft' ? 'draft' : 'publish';
        if (!$row || (!$managed && (int) $row['post_author'] !== $user) || $row['post_status'] !== $before_status ||
            ($managed ? ($row['post_type'] !== $grant['remote_object_type'] || artexseo_release_managed_path($db, $row, true) !== $path ||
                artexseo_inventory_path(get_permalink($object) ?: '', $identity['origin']) !== $path) : !artexseo_release_path_matches($row, $path)) ||
            !hash_equals(artexseo_release_version($row, $latest, $old_featured), $grant['remote_object_revision']) ||
            !hash_equals(artexseo_bridge_fields_hash(artexseo_release_fields($row, $old_featured) + $current_seo), $grant['expected_before_hash'])) {
            throw new DomainException('object_version_changed');
        }
        if ($action === 'publish_owned_draft') {
            $parent = artexseo_release_parent($db, $wire['parent_operation_id'], $grant, 'create_reviewed_draft', $path);
            if (isset($grant['topic_admission_id']) && $grant['topic_admission_id'] !==
                artexseo_release_read_admission($db, $object, $grant['site_id'], $grant['remote_site_identity'], $path, true)) {
                throw new DomainException('parent_changed');
            }
            artexseo_release_seo_check_parent($wire, $parent);
            if ($row['post_title'] !== $fields['title'] || $row['post_content'] !== $fields['content'] || $old_featured !== $featured || $seo_changed ||
                $media && ($parent['manifest_sha256'] ?? '') !== $wire['media']['manifest_sha256']) {
                throw new DomainException('field_changed');
            }
        } elseif (!$managed && ($row['post_title'] !== $fields['title'] || $row['post_content'] === $fields['content'] && $old_featured === $featured && !$seo_changed)) {
            throw new DomainException('field_changed');
        }
        if ($managed) {
            $title_changed = $row['post_title'] !== $fields['title'];
            $body_changed = $row['post_content'] !== $fields['content'];
            if ((!$title_changed && !$body_changed && !$seo_changed) || $featured !== $old_featured ||
                !artexseo_release_managed_authorized($identity, $row['post_type'], $path, $title_changed, $body_changed) ||
                ($title_changed && $action !== 'restore_release_update' &&
                    (trim($fields['title']) === '' || preg_match('/[<>\[\]\x00-\x1f]/', $fields['title']))) ||
                ((!$seo || $body_changed) && (!array_key_exists('body', $wire) ||
                    !artexseo_release_managed_body_supported($object, $row['post_content'])))) {
                throw new DomainException('field_changed');
            }
            if (array_key_exists('body', $wire)) {
                artexseo_release_check_managed_body($wire, $row['post_content']);
            }
        } elseif ($media) {
            artexseo_release_check_rich_body($wire, $row['post_content'], $assets, $old_featured);
        } elseif ($action !== 'publish_owned_draft' && (!$seo || $row['post_content'] !== $fields['content'] || isset($wire['body']))) {
            if ($seo && !isset($wire['body']) && !artexseo_release_plain_body($fields['content'])) {
                throw new DomainException('body_scope');
            }
            artexseo_release_check_body($wire, $row['post_content']);
        }
        if ($action === 'restore_release_update') {
            $prior = artexseo_release_parent($db, $wire['parent_operation_id'], $grant, 'update_published_post', $path);
            artexseo_release_seo_check_parent($wire, $prior);
            if (!hash_equals($prior['before_hash'], $grant['expected_after_hash']) ||
                $media && ($prior['manifest_sha256'] ?? '') !== $wire['media']['manifest_sha256']) {
                throw new DomainException('field_changed');
            }
        }
        $local = current_time('mysql');
        $utc = gmdate('Y-m-d H:i:s');
        if ($action === 'publish_owned_draft') {
            artexseo_release_default_category($db, $object);
            artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->posts
                SET post_status='publish',post_date=%s,post_date_gmt=%s,post_modified=%s,post_modified_gmt=%s WHERE ID=%d",
                $local, $utc, $local, $utc, $object));
        } elseif ($managed) {
            artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->posts
                SET post_title=%s,post_content=%s,post_modified=%s,post_modified_gmt=%s WHERE ID=%d",
                $fields['title'], $fields['content'], $local, $utc, $object));
        } else {
            artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->posts
                SET post_content=%s,post_modified=%s,post_modified_gmt=%s WHERE ID=%d", $fields['content'], $local, $utc, $object));
        }
        if ($media && $old_featured !== $featured) {
            artexseo_release_set_featured($db, $object, $meta_id, $featured);
        }
        $revision = artexseo_bridge_insert_post($db, $fields['title'], $fields['content'], $user, 'revision', $object);
        artexseo_bridge_query($db, $wpdb->prepare(
            "UPDATE $wpdb->posts SET post_excerpt=%s WHERE ID=%d", $row['post_excerpt'], $revision
        ));
        if ($media || $managed) {
            artexseo_release_set_featured($db, $revision, 0, $featured);
        }
    }
    if ($seo) {
        artexseo_release_seo_save($db, $object, $original_seo, $fields);
    }
    $after = artexseo_bridge_post($db, $object);
    $latest = artexseo_release_revision($db, $object, true);
    $after_featured = $media || $managed ? artexseo_release_featured($db, $object, true)[1] : null;
    $after_seo = $seo ? artexseo_release_seo_fields(artexseo_release_seo_rows($db, $object, true), $seo_identity) : array();
    if (!$after || ($managed ? artexseo_release_managed_path($db, $after, true) !== $path || $after['post_author'] !== $before['post_author'] :
            !artexseo_release_path_matches($after, $path)) || (int) ($latest['ID'] ?? 0) !== $revision ||
        !hash_equals(artexseo_bridge_fields_hash(artexseo_release_fields($after, $after_featured) + $after_seo), $grant['expected_after_hash'])) {
        throw new DomainException('readback_mismatch');
    }
    return array($object, $revision, artexseo_release_version($after, $latest, $after_featured), $before);
}

function artexseo_release_execute(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    if (strlen($request->get_body()) > 2 * 1024 * 1024) {
        return artexseo_bridge_error('payload_limit', 413);
    }
    $input = $request->get_json_params();
    if (!is_array($input) || !artexseo_bridge_keys($input, array('release_id','fence','issued_ms','expires_ms','payload_sha256','payload','signature'))) {
        return artexseo_bridge_error('input', 400);
    }
    $id = $input['release_id'];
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
        !hash_equals(hash_hmac('sha256', implode("\n", array(ARTEXSEO_PUBLISH_CONTRACT, $id, $site, $remote, $input['fence'],
            $issued, $expires, $hash)), $secret), $input['signature'])) {
        return artexseo_bridge_error('permit', 403);
    }
    $identity = artexseo_release_identity_record();
    if (!artexseo_release_storage()) {
        return artexseo_bridge_error('storage', 503);
    }
    $db = $wpdb->dbh;
    $table = artexseo_bridge_table();
    $user = get_current_user_id();
    try {
        $decoded = json_decode($wire, true, 24, JSON_THROW_ON_ERROR);
        if (!is_array($decoded)) {
            return artexseo_bridge_error('input', 400);
        }
        // Use WordPress's own reserved-slug logic before opening the native transaction.
        $slugValid = true;
        $path = $decoded['path'] ?? '';
        $target = $decoded['grant']['remote_object_id'] ?? null;
        $action = $decoded['grant']['allowed_action'] ?? '';
        $admission = $decoded['grant']['topic_admission_id'] ?? null;
        if (is_string($path) && is_int($target) && $target >= 0 &&
            in_array($action, array('create_reviewed_draft', 'publish_owned_draft'), true) &&
            artexseo_release_path_authorized($path, $action, $admission, $identity)) {
            $slugValid = artexseo_release_slug_available($path, $target);
        }
        $db = $wpdb->dbh;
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
            if (!in_array(($prior['contract_version'] ?? ''), artexseo_release_contracts(), true) ||
                $prior['site_id'] !== $site || $prior['remote_site_identity'] !== $remote) {
                throw new DomainException('key_conflict');
            }
            $db->rollback();
            return artexseo_release_effects_response($prior);
        }
        $grant = artexseo_release_command($decoded, $identity, $id, $issued, $expires);
        if (!$slugValid) {
            throw new DomainException('path_conflict');
        }
        list($object, $revision, $version, $before) = artexseo_release_apply($db, $decoded, $grant, $identity, $expires);
        $result = array(
            'contract_version' => $decoded['contract_version'], 'release_id' => $id, 'payload_hash' => $hash,
            'site_id' => $site, 'remote_site_identity' => $remote, 'allowed_action' => $grant['allowed_action'],
            'remote_object_id' => $object, 'remote_revision_id' => $revision, 'remote_version' => $version,
            'before_hash' => $grant['expected_before_hash'], 'after_hash' => $grant['expected_after_hash'],
            'approval_id' => $grant['approval_id'], 'connection_id' => $grant['connection_id'],
            'connection_revision' => $grant['connection_revision'], 'policy_id' => $grant['policy_id'],
            'policy_revision' => $grant['policy_revision'], 'capability_version' => $grant['capability_version'],
            'task_id' => $grant['task_id'], 'proposal_id' => $grant['proposal_id'], 'proposal_revision' => $grant['proposal_revision'],
            'content_hash' => $grant['content_hash'], 'source_hash' => $grant['source_hash'], 'qa_hash' => $grant['qa_hash'],
        );
        if (isset($decoded['parent_operation_id'])) {
            $result['parent_operation_id'] = $decoded['parent_operation_id'];
        }
        if (isset($grant['topic_admission_id'])) {
            $result['topic_admission_id'] = $grant['topic_admission_id'];
            $result['path'] = $decoded['path'];
        }
        if (isset($grant['page_update_admission_id'])) {
            $result['page_update_admission_id'] = $grant['page_update_admission_id'];
            $result['remote_object_type'] = $grant['remote_object_type'];
            $result['path'] = $decoded['path'];
        }
        if ($decoded['contract_version'] === ARTEXSEO_SEO_PUBLISH_CONTRACT) {
            $result['seo_metadata_adapter'] = $decoded['fields']['seo_adapter'];
            $result['seo_metadata_capability_version'] = $decoded['fields']['seo_adapter_version'];
            if (isset($decoded['seo_original_head'])) {
                $result['seo_original_head'] = artexseo_release_seo_head($decoded['seo_original_head']);
            }
        }
        if (artexseo_release_has_media($decoded)) {
            $result['manifest_sha256'] = $decoded['media']['manifest_sha256'];
        }
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET result=%s WHERE execution_id=%s", wp_json_encode($result), $id));
        $effects = artexseo_release_effects_table();
        artexseo_bridge_query($db, $wpdb->prepare(
            "INSERT INTO $effects(operation_id,before_post) VALUES(%s,%s)", $id,
            $before ? json_encode($before, JSON_THROW_ON_ERROR) : ''
        ));
        if ($expires <= (int) floor(microtime(true) * 1000)) {
            throw new DomainException('permit_expired');
        }
        if (!$db->commit()) {
            throw new RuntimeException('storage');
        }
    } catch (Throwable $error) {
        try {
            $db->rollback();
        } catch (Throwable $ignored) {
        }
        $conflict = $error instanceof DomainException;
        return artexseo_bridge_error($conflict ? $error->getMessage() : 'storage', $conflict ? 409 : 503);
    }
    artexseo_release_finish_effects($id);
    return artexseo_release_effects_response($result, 201);
}

add_action('rest_api_init', static function (): void {
    foreach (array(
        array('/identity', 'GET', 'artexseo_release_identity'),
        array('/create-target', 'GET', 'artexseo_release_create_target'),
        array('/inventory', 'GET', 'artexseo_release_inventory'),
        array('/managed-objects/(?P<id>[1-9][0-9]*)', 'GET', 'artexseo_release_managed_object'),
        array('/objects/(?P<id>[1-9][0-9]*)', 'GET', 'artexseo_release_object'),
        array('/releases/(?P<id>[0-9a-f-]{36})', 'GET', 'artexseo_release_result'),
        array('/releases', 'POST', 'artexseo_release_execute'),
    ) as list($route, $method, $callback)) {
        register_rest_route('artexseo/v3', $route, array('methods' => $method, 'callback' => $callback,
            'permission_callback' => 'artexseo_release_auth'));
    }
});
