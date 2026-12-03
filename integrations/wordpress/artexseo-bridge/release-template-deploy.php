<?php

defined('ABSPATH') || exit;

const ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT = 'WordPressTemplateDeployment@1';
const ARTEXSEO_TEMPLATE_BATCH_EVIDENCE_CONTRACT = 'WordPressTemplateBatchEvidence@1';
const ARTEXSEO_TEMPLATE_LARGE_BATCH_EVIDENCE_CONTRACT = 'WordPressTemplateBatchEvidence@2';
const ARTEXSEO_TEMPLATE_BATCH_SIZE = 12;
const ARTEXSEO_TEMPLATE_MAX_BATCHED_ROUTES = 100;
const ARTEXSEO_TEMPLATE_MAX_CAPACITY_ROUTES = 512;

function artexseo_template_batch_route_limit(): int {
    $limit = defined('ARTEXSEO_BRIDGE_TEMPLATE_MAX_IMPACT_ROUTES') ? ARTEXSEO_BRIDGE_TEMPLATE_MAX_IMPACT_ROUTES : null;
    return is_int($limit) && $limit > ARTEXSEO_TEMPLATE_MAX_BATCHED_ROUTES && $limit <= ARTEXSEO_TEMPLATE_MAX_CAPACITY_ROUTES
        ? $limit : ARTEXSEO_TEMPLATE_MAX_BATCHED_ROUTES;
}

function artexseo_template_deployment_adapters(): array {
    if (artexseo_template_discovery_capability() === '' || !current_user_can('artexseo_discover_templates') || !artexseo_release_storage()) {
        return array();
    }
    $adapters = array();
    if (artexseo_block_template_deployment_enabled()) {
        $adapters[] = 'block_theme';
    }
    if (function_exists('artexseo_elementor_deployment_enabled') && artexseo_elementor_deployment_enabled()) {
        $adapters[] = 'elementor_document';
    }
    return $adapters;
}

function artexseo_template_batch_evidence(mixed $coverage, array $routes, string $impact, string $code_qa, int $expires, bool $restore): bool {
    if (!is_array($coverage) || !artexseo_bridge_keys($coverage,
        array('contract_version','candidate_sha256','impact_manifest_sha256','valid_until_ms','batches'), array('route_limit')) ||
        !artexseo_bridge_hash($coverage['candidate_sha256']) || !artexseo_bridge_hash($impact) ||
        $coverage['impact_manifest_sha256'] !== $impact || !is_int($coverage['valid_until_ms']) ||
        $coverage['valid_until_ms'] <= 0 || (!$restore && $coverage['valid_until_ms'] < $expires) ||
        !is_array($coverage['batches']) || !array_is_list($coverage['batches'])) {
        return false;
    }
    $count = count($routes);
    if ($coverage['contract_version'] === ARTEXSEO_TEMPLATE_BATCH_EVIDENCE_CONTRACT) {
        if (array_key_exists('route_limit', $coverage) || $count > ARTEXSEO_TEMPLATE_MAX_BATCHED_ROUTES) {
            return false;
        }
    } elseif ($coverage['contract_version'] === ARTEXSEO_TEMPLATE_LARGE_BATCH_EVIDENCE_CONTRACT) {
        $limit = $coverage['route_limit'] ?? null;
        if (!is_int($limit) || $count <= ARTEXSEO_TEMPLATE_MAX_BATCHED_ROUTES ||
            $count > $limit || $limit > artexseo_template_batch_route_limit()) {
            return false;
        }
    } else {
        return false;
    }
    $groups = array_chunk($routes, ARTEXSEO_TEMPLATE_BATCH_SIZE);
    if (count($coverage['batches']) !== count($groups)) {
        return false;
    }
    for ($index = 1; $index < count($routes); ++$index) {
        if (strcmp($routes[$index - 1], $routes[$index]) >= 0) {
            return false;
        }
    }
    $hashes = $reviews = array();
    foreach ($coverage['batches'] as $index => $batch) {
        if (!is_array($batch) || !artexseo_bridge_keys($batch, array('number','routes','evidence_sha256','visual_qa_id')) ||
            $batch['number'] !== $index + 1 || $batch['routes'] !== $groups[$index] ||
            !artexseo_bridge_hash($batch['evidence_sha256']) || isset($hashes[$batch['evidence_sha256']]) ||
            !artexseo_bridge_uuid($batch['visual_qa_id']) || $batch['visual_qa_id'] === '00000000-0000-0000-0000-000000000000' ||
            $batch['visual_qa_id'] === $code_qa || isset($reviews[$batch['visual_qa_id']])) {
            return false;
        }
        $hashes[$batch['evidence_sha256']] = true;
        $reviews[$batch['visual_qa_id']] = true;
    }
    return true;
}

function artexseo_template_deployment_evidence(mixed $proof, string $check, int $expires, bool $restore): bool {
    if (!is_array($proof) || !artexseo_bridge_keys($proof, array('code_qa_id','visual_qa_id','checks','affected_routes','preview'),
        array('impact_manifest_sha256','batch_evidence')) ||
        (array_key_exists('impact_manifest_sha256', $proof) && !artexseo_bridge_hash($proof['impact_manifest_sha256'])) ||
        !artexseo_bridge_uuid($proof['code_qa_id']) || !artexseo_bridge_uuid($proof['visual_qa_id']) || $proof['code_qa_id'] === $proof['visual_qa_id'] ||
        !is_array($proof['checks']) || !array_is_list($proof['checks']) || count($proof['checks']) > 16 || !in_array($check, $proof['checks'], true) ||
        !is_array($proof['affected_routes']) || !array_is_list($proof['affected_routes']) || !$proof['affected_routes'] ||
        count($proof['affected_routes']) > artexseo_template_batch_route_limit() || !is_array($proof['preview']) || !array_is_list($proof['preview']) ||
        count($proof['preview']) !== 2 * count($proof['affected_routes'])) {
        return false;
    }
    foreach ($proof['checks'] as $passed) {
        if (!is_string($passed) || preg_match('/^[a-z0-9_-]{1,48}$/D', $passed) !== 1) {
            return false;
        }
    }
    $routes = array();
    foreach ($proof['affected_routes'] as $route) {
        if (!is_string($route) || !artexseo_template_safe_path($route) || isset($routes[$route])) {
            return false;
        }
        $routes[$route] = array();
    }
    if (array_key_exists('batch_evidence', $proof)) {
        if (!artexseo_template_batch_evidence($proof['batch_evidence'], $proof['affected_routes'],
            $proof['impact_manifest_sha256'] ?? '', $proof['code_qa_id'], $expires, $restore)) {
            return false;
        }
    } elseif (count($proof['affected_routes']) > ARTEXSEO_TEMPLATE_BATCH_SIZE) {
        return false;
    }
    foreach ($proof['preview'] as $preview) {
        if (!is_array($preview) || !artexseo_bridge_keys($preview, array('path','width','sha256')) || !is_string($preview['path']) ||
            !isset($routes[$preview['path']]) || !in_array($preview['width'], array(1440, 412), true) ||
            isset($routes[$preview['path']][$preview['width']]) || !artexseo_bridge_hash($preview['sha256'])) {
            return false;
        }
        $routes[$preview['path']][$preview['width']] = true;
    }
    return true;
}

function artexseo_template_deployment_command(array $wire, string $operation, array $identity, int $expires): array {
    if (!artexseo_bridge_keys($wire, array('contract_version','adapter','operation_id','site_id','remote_site_identity','capability_version',
        'task_id','policy_revision','theme','theme_version','base_version','target_version','patch','patch_sha256','evidence','deadline'),
        array('parent_operation_id'))) {
        throw new DomainException('template_deployment_scope');
    }
    $type = $wire['adapter'];
    $check = $type === 'block_theme' ? 'block_schema' : 'elementor_native_schema';
    $deadline = is_string($wire['deadline']) ? strtotime($wire['deadline']) : false;
    $theme = wp_get_theme();
    if ($wire['contract_version'] !== ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT || $wire['operation_id'] !== $operation ||
        !in_array($type, $identity['template_deployment_adapters'] ?? array(), true) || $wire['site_id'] !== $identity['site_id'] ||
        $wire['remote_site_identity'] !== $identity['remote_site_identity'] || $wire['capability_version'] !== $identity['capability_version'] ||
        !artexseo_bridge_uuid($wire['task_id']) || !is_int($wire['policy_revision']) || $wire['policy_revision'] < 1 ||
        $wire['theme'] !== $theme->get_stylesheet() || $wire['theme_version'] !== $theme->get('Version') ||
        !artexseo_bridge_hash($wire['base_version']) || !artexseo_bridge_hash($wire['target_version']) ||
        !is_string($wire['patch']) || strlen($wire['patch']) > 1024 * 1024 || !artexseo_bridge_hash($wire['patch_sha256']) ||
        !hash_equals(hash('sha256', $wire['patch']), $wire['patch_sha256']) ||
        !artexseo_template_deployment_evidence($wire['evidence'], $check, $expires, isset($wire['parent_operation_id'])) ||
        $deadline === false || $deadline * 1000 < $expires ||
        (array_key_exists('parent_operation_id', $wire) && (!artexseo_bridge_uuid($wire['parent_operation_id']) || $wire['parent_operation_id'] === $operation))) {
        throw new DomainException('template_deployment_scope');
    }
    $patch = json_decode($wire['patch'], true, 40, JSON_THROW_ON_ERROR);
    if (!is_array($patch) || array_is_list($patch)) {
        throw new DomainException('template_patch_shape');
    }
    return $patch;
}

function artexseo_template_deployment_result(array $stored, int $status = 200): WP_REST_Response {
    unset($stored['private_restore'], $stored['theme'], $stored['theme_version'], $stored['policy_revision'], $stored['impact_manifest_sha256']);
    unset($stored['batch_evidence_sha256']);
    return artexseo_bridge_uncached($stored, $status);
}

function artexseo_template_deployment_finish(array $prior): array {
    global $wpdb;
    if (($prior['adapter'] ?? '') !== 'elementor_document' || ($prior['resource_state'] ?? '') !== 'pending' ||
        !function_exists('artexseo_elementor_deployment_finish') || !artexseo_elementor_deployment_enabled()) {
        return $prior;
    }
    $db = $wpdb->dbh;
    $operation = $prior['operation_id'];
    $table = artexseo_bridge_table();
    try {
        artexseo_bridge_query($db, 'SET TRANSACTION ISOLATION LEVEL READ COMMITTED');
        if (!$db->begin_transaction()) {
            return $prior;
        }
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT result FROM $table WHERE execution_id=%s AND owner_id=%d FOR UPDATE",
            $operation, get_current_user_id()));
        $stored = !empty($row['result']) ? json_decode($row['result'], true, 48, JSON_THROW_ON_ERROR) : array();
        if (!$stored || ($stored['payload_sha256'] ?? '') !== $prior['payload_sha256']) {
            $db->rollback();
            return $prior;
        }
        if ($stored['resource_state'] !== 'pending') {
            $db->rollback();
            return $stored;
        }
        $outcome = artexseo_elementor_deployment_finish($db, $stored['target'], $stored['after_version']);
        $state = $outcome['resource_state'] ?? '';
        if (!in_array($state, array('pending','superseded','complete'), true)) {
            throw new RuntimeException('template_resource_result');
        }
        $stored['resource_attempts'] = (int) ($stored['resource_attempts'] ?? 0) + 1;
        $stored['resource_state'] = $state;
        $reason = $outcome['resource_reason'] ?? '';
        if (is_string($reason) && preg_match('/^[a-z0-9_]{1,80}$/D', $reason) === 1) {
            $stored['resource_reason'] = $reason;
        } else {
            unset($stored['resource_reason']);
        }
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET result=%s WHERE execution_id=%s", wp_json_encode($stored), $operation));
        if (!$db->commit()) {
            throw new RuntimeException('storage');
        }
        return $stored;
    } catch (Throwable $error) {
        $db->rollback();
        return $prior;
    }
}

function artexseo_template_deployment_lookup(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $table = artexseo_bridge_table();
    $owner = get_current_user_id();
    $id = $request['id'];
    if (!artexseo_bridge_uuid($id) || !artexseo_bridge_storage()) {
        return artexseo_bridge_error('template_deployment_absent', 404);
    }
    try {
        $row = artexseo_bridge_row($wpdb->dbh, $wpdb->prepare("SELECT result FROM $table WHERE execution_id=%s AND owner_id=%d", $id, $owner));
        $stored = !empty($row['result']) ? json_decode($row['result'], true, 48, JSON_THROW_ON_ERROR) : array();
        if (($stored['contract_version'] ?? '') !== ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT || ($stored['site_id'] ?? '') !== artexseo_bridge_scope() ||
            ($stored['remote_site_identity'] ?? '') !== get_option('artexseo_bridge_identity')) {
            return artexseo_bridge_error('template_deployment_absent', 404);
        }
        return artexseo_template_deployment_result(artexseo_template_deployment_finish($stored));
    } catch (Throwable $error) {
        return artexseo_bridge_error('storage', 503);
    }
}

function artexseo_template_operation_lock_name(string $table, string $operation): string {
    return hash('sha256', DB_NAME . '/' . $table . '/template-operation/' . $operation);
}

function artexseo_template_deployment_absence(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $operation = $request['id'];
    $site = artexseo_bridge_scope();
    $remote = get_option('artexseo_bridge_identity');
    $secret = artexseo_bridge_secret();
    $nonce = $request->get_param('challenge');
    $expires = $request->get_param('expires_ms');
    $deadline = $request->get_param('deadline_ms');
    $payload_hash = $request->get_param('payload_sha256');
    $proof = $request->get_param('proof');
    $now = (int) floor(microtime(true) * 1000);
    if (!artexseo_bridge_uuid($operation) || $site === '' || !artexseo_bridge_uuid($remote) || $secret === '' ||
        !artexseo_bridge_uuid($nonce) || !is_string($expires) || !preg_match('/^[0-9]{13}$/D', $expires) ||
        !is_string($deadline) || !preg_match('/^[0-9]{13}$/D', $deadline) || (int) $expires <= $now ||
        (int) $expires > $now + 10000 || !artexseo_bridge_hash($payload_hash) || !artexseo_bridge_hash($proof)) {
        return artexseo_bridge_error('template_absence_permit', 403);
    }
    $tuple = array(ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, 'absence', $operation, $site, $remote, $nonce, $expires, $deadline, $payload_hash);
    if (!hash_equals(hash_hmac('sha256', implode("\n", $tuple), $secret), $proof)) {
        return artexseo_bridge_error('template_absence_permit', 403);
    }
    if ($now < (int) $deadline + 2000) {
        return artexseo_bridge_error('template_absence_unsettled', 409);
    }
    if (!artexseo_release_storage()) {
        return artexseo_bridge_error('storage', 503);
    }
    $db = $wpdb->dbh;
    $table = artexseo_bridge_table();
    $lock = artexseo_template_operation_lock_name($table, $operation);
    $held = false;
    try {
        $row = artexseo_bridge_row($db, $wpdb->prepare('SELECT GET_LOCK(%s,0) AS held', $lock));
        $held = (int) ($row['held'] ?? 0) === 1;
        if (!$held) {
            return artexseo_bridge_error('template_absence_unsettled', 409);
        }
        // The same operation lock is held from POST admission through commit.
        // A late executor must recheck its permit while holding that lock.
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT execution_id FROM $table WHERE execution_id=%s", $operation));
        if (!empty($row['execution_id'])) {
            return artexseo_bridge_error('template_absence_unsettled', 409);
        }
        $payload = wp_json_encode(array('operation_id' => $operation, 'site_id' => $site,
            'remote_site_identity' => $remote, 'payload_sha256' => $payload_hash, 'deadline_ms' => (int) $deadline,
            'checked_ms' => (int) floor(microtime(true) * 1000), 'state' => 'not_executed'));
        if (!is_string($payload)) {
            return artexseo_bridge_error('storage', 503);
        }
        $response = new WP_REST_Response(array('payload' => $payload, 'proof' => hash_hmac('sha256',
            implode("\n", array_merge($tuple, array(hash('sha256', $payload)))), $secret)));
        $response->header('Cache-Control', 'no-store, private');
        return $response;
    } catch (Throwable $error) {
        return artexseo_bridge_error('storage', 503);
    } finally {
        if ($held) {
            artexseo_bridge_row($db, $wpdb->prepare('SELECT RELEASE_LOCK(%s)', $lock));
        }
    }
}

function artexseo_template_deployment_execute(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $packet = $request->get_json_params();
    $site = artexseo_bridge_scope();
    $remote = get_option('artexseo_bridge_identity');
    $secret = artexseo_bridge_secret();
    if (!is_array($packet) || !artexseo_bridge_keys($packet, array('operation_id','fence','issued_ms','expires_ms','payload_sha256','payload','signature')) ||
        !artexseo_bridge_uuid($packet['operation_id']) || !artexseo_bridge_hash($packet['fence']) || !artexseo_bridge_hash($packet['payload_sha256']) ||
        !artexseo_bridge_hash($packet['signature']) || !is_string($packet['payload']) || strlen($packet['payload']) > 1536 * 1024 ||
        $site === '' || !artexseo_bridge_uuid($remote) || $secret === '' || !is_int($packet['issued_ms']) || !is_int($packet['expires_ms'])) {
        return artexseo_bridge_error('template_deployment_permit', 403);
    }
    $operation = $packet['operation_id'];
    $issued = $packet['issued_ms'];
    $expires = $packet['expires_ms'];
    $hash = $packet['payload_sha256'];
    $now = (int) floor(microtime(true) * 1000);
    $proof = hash_hmac('sha256', implode("\n", array(ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, $operation, $site, $remote, $packet['fence'],
        $issued, $expires, $hash)), $secret);
    if ($issued > $now + 2000 || $expires <= $now || $expires <= $issued || $expires - $issued > 8000 ||
        !hash_equals(hash('sha256', $packet['payload']), $hash) || !hash_equals($proof, $packet['signature'])) {
        return artexseo_bridge_error('template_deployment_permit', 403);
    }
    if (!artexseo_release_storage()) {
        return artexseo_bridge_error('storage', 503);
    }
    $identity = artexseo_release_identity_record();
    $user = get_current_user_id();
    $db = $wpdb->dbh;
    $table = artexseo_bridge_table();
    $adapter = '';
    $target = array();
    $target_lock = '';
    $operation_lock = artexseo_template_operation_lock_name($table, $operation);
    $operation_held = false;
    try {
        $wire = json_decode($packet['payload'], true, 32, JSON_THROW_ON_ERROR);
        if (!is_array($wire)) {
            throw new DomainException('template_deployment_scope');
        }
        $lock = artexseo_bridge_row($db, $wpdb->prepare('SELECT GET_LOCK(%s,0) AS held', $operation_lock));
        $operation_held = (int) ($lock['held'] ?? 0) === 1;
        if (!$operation_held) {
            return artexseo_bridge_error('template_operation_busy', 503);
        }
        if ($expires <= (int) floor(microtime(true) * 1000)) {
            return artexseo_bridge_error('template_deployment_permit', 403);
        }
        artexseo_bridge_query($db, 'SET TRANSACTION ISOLATION LEVEL READ COMMITTED');
        if (!$db->begin_transaction()) {
            throw new RuntimeException('storage');
        }
        artexseo_bridge_query($db, $wpdb->prepare("INSERT INTO $table (execution_id,owner_id,payload_hash,result)
            VALUES(%s,%d,%s,'') ON DUPLICATE KEY UPDATE execution_id=execution_id", $operation, $user, $hash));
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT owner_id,payload_hash,result FROM $table WHERE execution_id=%s FOR UPDATE", $operation));
        if ((int) $row['owner_id'] !== $user || !hash_equals($row['payload_hash'], $hash)) {
            throw new DomainException('key_conflict');
        }
        if ($row['result'] !== '') {
            $stored = json_decode($row['result'], true, 48, JSON_THROW_ON_ERROR);
            if (($stored['contract_version'] ?? '') !== ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT || $stored['site_id'] !== $site || $stored['remote_site_identity'] !== $remote) {
                throw new DomainException('key_conflict');
            }
            $db->rollback();
            return artexseo_template_deployment_result(artexseo_template_deployment_finish($stored));
        }
        $patch = artexseo_template_deployment_command($wire, $operation, $identity, $expires);
        $adapter = $wire['adapter'];
        if ($adapter === 'block_theme') {
            $target_lock = artexseo_block_template_lock($db, $patch);
        }
        $parent_id = $wire['parent_operation_id'] ?? '';
        $parent = null;
        $batch_evidence = isset($wire['evidence']['batch_evidence']) ? hash('sha256', wp_json_encode($wire['evidence']['batch_evidence'])) : '';
        if ($parent_id !== '') {
            $prior = artexseo_bridge_row($db, $wpdb->prepare("SELECT result FROM $table WHERE execution_id=%s AND owner_id=%d FOR UPDATE", $parent_id, $user));
            $parent = !empty($prior['result']) ? json_decode($prior['result'], true, 48, JSON_THROW_ON_ERROR) : null;
            if (($parent['contract_version'] ?? '') !== ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT || isset($parent['parent_operation_id']) ||
                $parent['site_id'] !== $site || $parent['remote_site_identity'] !== $remote || $parent['adapter'] !== $adapter ||
                $parent['task_id'] !== $wire['task_id'] || $parent['theme'] !== $wire['theme'] || $parent['theme_version'] !== $wire['theme_version'] ||
                $parent['policy_revision'] !== $wire['policy_revision'] ||
                ($parent['impact_manifest_sha256'] ?? '') !== ($wire['evidence']['impact_manifest_sha256'] ?? '') ||
                ($parent['batch_evidence_sha256'] ?? '') !== $batch_evidence ||
                $parent['after_version'] !== $wire['base_version'] || $parent['before_state_sha256'] !== $wire['target_version']) {
                throw new DomainException('template_parent_changed');
            }
        }
        $saved = match ($adapter) {
            'block_theme' => artexseo_block_template_deployment_apply($db, $wire, $patch, $parent),
            'elementor_document' => artexseo_elementor_deployment_apply($db, $wire, $patch, $parent),
        };
        $target = $saved['target'];
        $stored = array('contract_version' => ARTEXSEO_TEMPLATE_DEPLOY_CONTRACT, 'adapter' => $adapter, 'operation_id' => $operation,
            'site_id' => $site, 'remote_site_identity' => $remote, 'task_id' => $wire['task_id'], 'theme' => $wire['theme'],
            'theme_version' => $wire['theme_version'], 'policy_revision' => $wire['policy_revision'], 'payload_sha256' => $hash,
            'patch_sha256' => $wire['patch_sha256'], 'target' => $target, 'before_version' => $saved['before_version'],
            'after_version' => $saved['after_version'], 'before_state_sha256' => $saved['before_state_sha256'] ?? $saved['before_version'],
            'after_state_sha256' => $saved['after_state_sha256'] ?? $saved['after_version'], 'private_restore' => $saved['private_restore']);
        if ($stored['before_version'] !== $wire['base_version'] || $stored['after_state_sha256'] !== $wire['target_version']) {
            throw new DomainException('template_postcondition');
        }
        if ($parent_id !== '') {
            $stored['parent_operation_id'] = $parent_id;
        }
        if (isset($wire['evidence']['impact_manifest_sha256'])) {
            $stored['impact_manifest_sha256'] = $wire['evidence']['impact_manifest_sha256'];
        }
        if ($batch_evidence !== '') {
            $stored['batch_evidence_sha256'] = $batch_evidence;
        }
        if ($adapter === 'elementor_document') {
            $stored['resource_state'] = 'pending';
            $stored['resource_attempts'] = 0;
        }
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $table SET result=%s WHERE execution_id=%s", wp_json_encode($stored), $operation));
        if ($expires <= (int) floor(microtime(true) * 1000) || !$db->commit()) {
            throw new RuntimeException('storage');
        }
    } catch (Throwable $error) {
        $db->rollback();
        if ($adapter === 'block_theme' && !empty($target['post_id'] ?? $patch['post_id'])) {
            clean_post_cache((int) ($target['post_id'] ?? $patch['post_id']));
        } elseif ($adapter === 'elementor_document' && is_int($patch['object_id'] ?? null) && $patch['object_id'] > 0 &&
            function_exists('artexseo_elementor_deployment_after_commit')) {
            artexseo_elementor_deployment_after_commit(array('object_id' => $patch['object_id']));
        }
        $known = $error instanceof DomainException;
        return artexseo_bridge_error($known ? $error->getMessage() : 'storage', $known ? 409 : 503);
    } finally {
        if ($target_lock !== '') {
            artexseo_bridge_row($db, $wpdb->prepare('SELECT RELEASE_LOCK(%s)', $target_lock));
        }
        if ($operation_held) {
            artexseo_bridge_row($db, $wpdb->prepare('SELECT RELEASE_LOCK(%s)', $operation_lock));
        }
    }
    if ($adapter === 'block_theme') {
        clean_post_cache((int) $target['post_id']);
    }
    return artexseo_template_deployment_result(artexseo_template_deployment_finish($stored), 201);
}

add_action('rest_api_init', static function (): void {
    register_rest_route('artexseo/v3', '/template-deployments', array('methods' => 'POST',
        'callback' => 'artexseo_template_deployment_execute', 'permission_callback' => 'artexseo_release_auth'));
    register_rest_route('artexseo/v3', '/template-deployments/(?P<id>[0-9a-f-]{36})', array('methods' => 'GET',
        'callback' => 'artexseo_template_deployment_lookup', 'permission_callback' => 'artexseo_release_auth'));
    register_rest_route('artexseo/v3', '/template-deployments/(?P<id>[0-9a-f-]{36})/absence', array('methods' => 'GET',
        'callback' => 'artexseo_template_deployment_absence', 'permission_callback' => 'artexseo_release_auth'));
});
