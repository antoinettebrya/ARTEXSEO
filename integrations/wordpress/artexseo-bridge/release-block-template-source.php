<?php

defined('ABSPATH') || exit;

const ARTEXSEO_BLOCK_TEMPLATE_SOURCE_CONTRACT = 'WordPressBlockTemplateSource@1';

function artexseo_block_template_source_read(WP_REST_Request $request): WP_REST_Response|WP_Error {
    global $wpdb;
    $identity = artexseo_release_identity_record();
    $secret = artexseo_bridge_secret();
    $nonce = $request->get_param('challenge');
    $kind = $request->get_param('kind');
    $block = $request->get_param('block_id');
    $post = $request->get_param('post_id');
    $raw_hash = $request->get_param('source_sha256');
    $effective = $request->get_param('effective_sha256');
    $revision = $request->get_param('source_revision');
    $mode = $request->get_param('mode');
    $postcondition = $mode === 'postcondition';
    if (!in_array('block_theme', $identity['template_deployment_adapters'] ?? array(), true) ||
        ($mode !== null && !$postcondition) ||
        !in_array($kind, array('wp_template','wp_template_part'), true) || !is_string($block) || !artexseo_block_template_slug($block) ||
        !is_string($post) || !ctype_digit($post) || (string) (int) $post !== $post ||
        !artexseo_bridge_hash($raw_hash) || ($postcondition ? $effective !== '' : !artexseo_bridge_hash($effective)) || !artexseo_bridge_hash($revision) ||
        !artexseo_inventory_valid_proof($nonce, $request->get_param('expires_ms'), $request->get_param('proof'), $identity, $secret,
            array(ARTEXSEO_BLOCK_TEMPLATE_SOURCE_CONTRACT, $postcondition ? 'postcondition' : 'request'),
            array($kind, $block, $post, $raw_hash, $effective, $revision))) {
        return artexseo_bridge_error('block_template_source_permit', 403);
    }
    $id = (int) $post;
    $rule = artexseo_block_template_rule($kind, $block);
    if (!$rule || $id === 0 && ($rule['create_override'] ?? false) !== true) {
        return artexseo_bridge_error('block_template_source_scope', 403);
    }
    $db = $wpdb->dbh;
    try {
        artexseo_bridge_query($db, 'SET TRANSACTION ISOLATION LEVEL REPEATABLE READ');
        if (!$db->begin_transaction(MYSQLI_TRANS_START_READ_ONLY)) {
            throw new RuntimeException('storage');
        }
        $source = artexseo_block_template_current($kind, $block, $id);
        // The deployment revision already incorporates the effective digest.
        // Receipt-bound callers do not need a separate public discovery read.
        if (!$source || $source['sha256'] !== $raw_hash || $source['revision'] !== $revision ||
            (!$postcondition && $source['effective_sha256'] !== $effective)) {
            throw new DomainException('block_template_source_changed');
        }
        if ($id === 0) {
            list(, $file, $value) = artexseo_block_template_file_snapshot(array('kind' => $kind, 'block_id' => $block, 'post_id' => 0));
            if ($file['revision'] !== $revision) {
                throw new DomainException('block_template_source_changed');
            }
        } else {
            // Compare to fresh InnoDB rows as WordPress may use an object cache.
            $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT post_content,post_type,post_status,post_password,post_modified_gmt
                FROM $wpdb->posts WHERE ID=%d", $id));
            $latest = artexseo_bridge_row($db, $wpdb->prepare("SELECT ID FROM $wpdb->posts WHERE post_parent=%d AND post_type='revision'
                AND post_status='inherit' ORDER BY post_date DESC,ID DESC LIMIT 1", $id));
            if (!$row || $row['post_type'] !== $kind || $row['post_status'] !== 'publish' || $row['post_password'] !== '' ||
                $row['post_modified_gmt'] !== $source['modified_gmt'] || (int) ($latest['ID'] ?? 0) !== $source['native_revision_id']) {
                throw new DomainException('block_template_source_changed');
            }
            $value = $row['post_content'];
        }
        if ($value === '' || strlen($value) > 120000 || preg_match('//u', $value) !== 1 || !hash_equals($raw_hash, hash('sha256', $value))) {
            throw new DomainException('block_template_source_changed');
        }
        if (!$db->commit()) {
            throw new RuntimeException('storage');
        }
        $theme = wp_get_theme();
        return artexseo_inventory_signed(array('contract_version' => ARTEXSEO_BLOCK_TEMPLATE_SOURCE_CONTRACT, 'kind' => $kind,
            'block_id' => $block, 'post_id' => $id, 'origin' => $source['origin'], 'theme' => $theme->get_stylesheet(),
            'theme_version' => $theme->get('Version'), 'source_sha256' => $raw_hash, 'effective_sha256' => $source['effective_sha256'],
            'source_revision' => $revision, 'value' => $value), 'response', ARTEXSEO_BLOCK_TEMPLATE_SOURCE_CONTRACT, $nonce, $identity, $secret);
    } catch (Throwable $error) {
        $db->rollback();
        return $error instanceof DomainException ? artexseo_bridge_error('block_template_source_changed', 409) : artexseo_bridge_error('storage', 503);
    }
}

add_action('rest_api_init', static function (): void {
    register_rest_route('artexseo/v3', '/block-template-source', array('methods' => 'GET',
        'callback' => 'artexseo_block_template_source_read', 'permission_callback' => 'artexseo_release_auth'));
});
