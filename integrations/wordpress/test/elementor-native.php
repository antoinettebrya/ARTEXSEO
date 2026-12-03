<?php
// WP-CLI fixture commands intentionally use the same native Elementor save
// and the same Bridge adapter as production.
require_once WP_PLUGIN_DIR . '/artexseo-bridge/release-elementor.php';
if (!defined('ARTEXSEO_BRIDGE_ELEMENTOR_DEPLOYMENTS')) {
    define('ARTEXSEO_BRIDGE_ELEMENTOR_DEPLOYMENTS', true);
}
if (!defined('ARTEXSEO_BRIDGE_RELEASE_ENABLED')) {
    define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
}
if (!defined('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES')) {
    define('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES', array(array('object_type' => 'page', 'prefix' => '/', 'fields' => array('content'))));
}

function fixture_elementor_assert(bool $passed, string $message): void {
    if (!$passed) {
        throw new RuntimeException($message);
    }
}

function fixture_elementor_widget(string $id, string $kind, array $settings): array {
    return array('id' => $id, 'elType' => 'widget', 'widgetType' => $kind, 'settings' => $settings, 'elements' => array());
}

function fixture_elementor_image(string $name, string $alt): array {
    $binary = base64_decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2eQAAAAASUVORK5CYII=');
    $upload = wp_upload_bits($name . '.png', null, $binary);
    fixture_elementor_assert(!$upload['error'], 'fixture media upload failed');
    $id = wp_insert_attachment(array('post_title' => $name, 'post_mime_type' => 'image/png', 'post_status' => 'inherit'),
        $upload['file'], 0, true);
    fixture_elementor_assert(is_int($id) && $id > 0, 'fixture media registration failed');
    update_post_meta($id, '_wp_attachment_image_alt', $alt);
    return array('id' => $id, 'url' => $upload['url']);
}

function fixture_elementor_seed(): void {
    $id = wp_insert_post(array('post_type' => 'page', 'post_status' => 'publish', 'post_name' => 'native-elementor',
        'post_title' => 'Native Elementor fixture', 'post_author' => 1), true);
    fixture_elementor_assert(is_int($id) && $id > 0, 'page creation failed');
    $old_image = fixture_elementor_image('native-elementor-before', 'Original visual evidence');
    fixture_elementor_image('native-elementor-after', 'Updated visual evidence');
    $document = \Elementor\Plugin::$instance->documents->get($id, false);
    $document->set_is_built_with_elementor(true);
    $elements = array(array(
        'id' => 'caab001', 'elType' => 'container',
        'settings' => array('flex_direction' => 'column'),
        'elements' => array(
            fixture_elementor_widget('caab002', 'heading', array('title' => 'Original Heading')),
            fixture_elementor_widget('caab003', 'text-editor', array('editor' => '<p>Original text with <strong>meaning</strong>.</p>')),
            fixture_elementor_widget('caab004', 'button', array('text' => 'Original Button', 'link' => array('url' => '/'))),
            fixture_elementor_widget('caab005', 'image', array('image' => $old_image, 'caption_source' => 'custom', 'caption' => 'Original caption')),
            fixture_elementor_widget('caab006', 'html', array('html' => '<div class="artex-protected">Protected widget output</div>')),
        ),
    ));
    fixture_elementor_assert($document->save(array('elements' => $elements)) && $document->is_built_with_elementor(), 'native document save failed');
    $snapshot = artexseo_elementor_snapshot($id);
    fixture_elementor_assert(count($snapshot['snapshot']['slots']) === 7, 'native document slot projection changed');
    echo $id . PHP_EOL;
}

function fixture_elementor_shared(): void {
    fixture_elementor_assert(!shortcode_exists('elementor-template'), 'Elementor Core unexpectedly registered the Pro template shortcode');
    fixture_elementor_assert(!\Elementor\Modules\Components\Components_Access_Controller::can_create(),
        'Elementor Core unexpectedly supports creating an Atomic shared component');
    $manager = \Elementor\Plugin::$instance;
    $local = $manager->templates_manager->get_source('local');
    $elements = array(array('id' => 'daaa001', 'elType' => 'container', 'settings' => array(), 'elements' => array(
        fixture_elementor_widget('daaa002', 'heading', array('title' => 'Shared Elementor baseline')),
    )));
    $library = $local->save_item(array('title' => 'Shared source test', 'type' => 'container', 'content' => $elements));
    fixture_elementor_assert(is_int($library) && $library > 0 && get_post_type($library) === 'elementor_library', 'native library save failed');
    $source = $local->get_data(array('template_id' => $library));
    fixture_elementor_assert(!is_wp_error($source) && !empty($source['content']), 'native library import read failed');
    foreach (array('alpha', 'beta', 'copy', 'discard') as $consumer) {
        $id = wp_insert_post(array('post_type' => 'page', 'post_status' => 'publish', 'post_author' => 1,
            'post_name' => 'native-shared-' . $consumer, 'post_title' => 'Shared renderer consumer ' . $consumer,
            'post_content' => '<p>Separate page content</p>'), true);
        fixture_elementor_assert(is_int($id) && $id > 0, 'published consumer creation failed');
        if ($consumer === 'copy') {
            $document = $manager->documents->get($id, false);
            $document->set_is_built_with_elementor(true);
            fixture_elementor_assert($document->save(array('elements' => $source['content'])), 'native library copy failed');
        }
    }
    update_option('artexseo_fixture_elementor_library', $library, false);
    echo $library . PHP_EOL;
}

function fixture_elementor_shared_edit(int $id, string $phase): void {
    fixture_elementor_assert(in_array($phase, array('updated', 'restored'), true)
        && $id === (int) get_option('artexseo_fixture_elementor_library'), 'unexpected library fixture edit');
    $document = \Elementor\Plugin::$instance->documents->get($id, false);
    $elements = $document->get_elements_data();
    $elements[0]['elements'][0]['settings']['title'] = $phase === 'updated' ? 'Shared Elementor changed' : 'Shared Elementor baseline';
    fixture_elementor_assert($document->save(array('elements' => $elements)), 'native fixture library edit failed');
}

function fixture_elementor_preview(int $id): void {
    global $wpdb;
    $current = artexseo_elementor_snapshot($id);
    $snapshot = $current['snapshot'];
    $image = get_posts(array('post_type' => 'attachment', 'post_status' => 'inherit', 'name' => 'native-elementor-after',
        'numberposts' => 1, 'fields' => 'ids'))[0] ?? 0;
    fixture_elementor_assert((int) $image > 0, 'approved fixture media missing');
    $patch = array('contract_version' => ARTEXSEO_ELEMENTOR_EDITS, 'source_hash' => $snapshot['source_hash'], 'changes' => array(
        array('node_id' => 'caab001', 'field' => 'flex_direction', 'value' => 'row'),
        array('node_id' => 'caab002', 'field' => 'title', 'value' => 'Updated Native Heading'),
        array('node_id' => 'caab003', 'field' => 'editor', 'value' => '<p>Updated text with <strong>native meaning</strong>.</p>'),
        array('node_id' => 'caab004', 'field' => 'text', 'value' => 'Updated Native Button'),
        array('node_id' => 'caab004', 'field' => 'link', 'value' => '/link-target/'),
        array('node_id' => 'caab005', 'field' => 'image', 'value' => (int) $image),
        array('node_id' => 'caab005', 'field' => 'caption', 'value' => 'Updated native caption'),
    ));
    foreach (array(
        array('node_id' => 'caab006', 'field' => 'html', 'value' => '<div>Unapproved</div>'),
        array('node_id' => 'caab004', 'field' => 'link', 'value' => 'https://outside.invalid/'),
        array('node_id' => 'caab003', 'field' => 'editor', 'value' => '<p onclick="ignored()">Unsafe change</p>'),
    ) as $edit) {
        $invalid = $patch;
        $invalid['changes'] = array($edit);
        try {
            artexseo_elementor_plan($current, $invalid);
            throw new RuntimeException('unsafe fixture change produced a plan');
        } catch (DomainException $expected) {
            fixture_elementor_assert($expected->getMessage() !== '', 'rejected patch omitted cause');
        }
    }
    $plan = artexseo_elementor_plan($current, $patch);
    fixture_elementor_assert(artexseo_elementor_snapshot($id)['snapshot']['source_hash'] === $snapshot['source_hash'],
        'preflight changed the native document');
    $connection = $wpdb->dbh;
    $unexpected_hook = static function (array $data): array {
        $data['elements'][0]['elements'][4]['settings']['html'] = '<div>Unexpected hook side effect</div>';
        return $data;
    };
    add_filter('elementor/document/save/data', $unexpected_hook);
    $connection->begin_transaction();
    try {
        artexseo_elementor_save_locked($connection, $id, $patch, $plan['target_hash']);
        throw new RuntimeException('unexpected native hook change was accepted');
    } catch (DomainException $expected) {
        fixture_elementor_assert($expected->getMessage() === 'elementor_native_roundtrip_changed', 'wrong cause for unexpected native data');
    } finally {
        $connection->rollback();
        remove_filter('elementor/document/save/data', $unexpected_hook);
        clean_post_cache($id);
        wp_cache_delete($id, 'post_meta');
    }
    fixture_elementor_assert(artexseo_elementor_snapshot($id)['snapshot']['source_hash'] === $snapshot['source_hash'],
        'rollback retained an unapproved native hook change');

    $target = array('object_id' => $id, 'object_type' => 'page', 'document_type' => 'wp-page', 'path' => '/native-elementor/');
    $forward = $target + array('edits' => $patch, 'approved_attachment_ids' => array((int) $image));
    $theme = wp_get_theme();
    echo wp_json_encode(array('theme' => $theme->get_stylesheet(), 'theme_version' => $theme->get('Version'),
        'document' => $snapshot, 'patch' => $forward, 'target_version' => $plan['target_hash'])) . PHP_EOL;
}

wp_set_current_user(1);
wp_get_current_user()->add_cap('artexseo_update_managed_objects');
switch ($args[0] ?? '') {
case 'seed':
    fixture_elementor_seed();
    break;
case 'runtime-render':
    $object_id = (int) $args[1];
    $current = artexseo_elementor_snapshot($object_id);
    $edits = json_decode(base64_decode($args[2], true), true, 32, JSON_THROW_ON_ERROR);
    $plan = artexseo_elementor_plan($current, $edits);
    fixture_elementor_assert($current['document']->save(array('elements' => $plan['elements'])), 'preview native save failed');
    $document = artexseo_elementor_snapshot($object_id);
    fixture_elementor_assert($document['snapshot']['source_hash'] === $plan['target_hash'], 'preview native reopen target mismatch');
    echo wp_json_encode(array('target_hash' => $plan['target_hash'], 'core' => get_bloginfo('version'))) . PHP_EOL;
    break;
case 'runtime-fail-published':
    $object_id = (int) $args[1];
    $source = artexseo_elementor_snapshot($object_id)['snapshot']['source_hash'];
    update_option('artexseo_fixture_elementor_runtime_fault', array('object' => $object_id, 'original' => $source,
        'short' => ($args[2] ?? '') === 'short_cache'), false);
    delete_option('artexseo_fixture_elementor_runtime_public_fault');
    delete_option('artexseo_fixture_elementor_cached_public');
    delete_option('artexseo_fixture_elementor_native_saves');
    break;
case 'runtime-set-heading':
    $object_id = (int) $args[1];
    $current = artexseo_elementor_snapshot($object_id);
    $title = $args[2] ?? 'Original Heading';
    foreach ($current['snapshot']['slots'] as $slot) {
        if ($slot['node_id'] === 'caab002' && $slot['field'] === 'title' && $slot['value'] === $title) {
            return;
        }
    }
    $edits = array('contract_version' => ARTEXSEO_ELEMENTOR_EDITS, 'source_hash' => $current['snapshot']['source_hash'],
        'changes' => array(array('node_id' => 'caab002', 'field' => 'title', 'value' => $title)));
    $plan = artexseo_elementor_plan($current, $edits);
    fixture_elementor_assert($current['document']->save(array('elements' => $plan['elements'])), 'fixture heading update failed');
    fixture_elementor_assert(artexseo_elementor_snapshot($object_id)['snapshot']['source_hash'] === $plan['target_hash'],
        'fixture reopened document disagreed with planned heading');
    break;
case 'plan':
    fixture_elementor_preview((int) ($args[1] ?? 0));
    break;
case 'shared':
    fixture_elementor_shared();
    break;
case 'shared-edit':
    fixture_elementor_shared_edit((int) ($args[1] ?? 0), $args[2] ?? '');
    break;
case 'unlock':
    delete_post_meta((int) ($args[1] ?? 0), '_edit_lock');
    break;
default:
    throw new RuntimeException('unknown Elementor fixture action');
}
