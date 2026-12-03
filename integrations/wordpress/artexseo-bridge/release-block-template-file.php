<?php

defined('ABSPATH') || exit;

function artexseo_block_template_file_snapshot(array $target): array {
    clearstatcache(true);
    $template = get_block_file_template($target['block_id'], $target['kind']);
    if (!$template instanceof WP_Block_Template || $template->source !== 'theme' || $template->id !== $target['block_id'] ||
        !function_exists('_get_block_template_file')) {
        throw new DomainException('block_template_file_unavailable');
    }
    $file = _get_block_template_file($target['kind'], $template->slug);
    $path = is_array($file) && is_string($file['path'] ?? null) ? $file['path'] : '';
    $role = $target['kind'] === 'wp_template' ? 'root' : 'part';
    $source = $path !== '' ? artexseo_template_file_source($path, $target['kind'], $role, $template->id) : array();
    $content = ($source['origin'] ?? '') === 'theme_file' ? file_get_contents($path, false, null, 0, 120001) : false;
    if (!is_string($content) || $content === '' || strlen($content) > 120000 || $source['sha256'] !== hash('sha256', $content)) {
        throw new DomainException('block_template_file_unavailable');
    }
    return array($template, artexseo_template_effective($source, $template->content), $content);
}

function artexseo_block_template_create_override(array $wire, array $patch, array $target): array {
    $before = artexseo_block_template_current($target['kind'], $target['block_id'], 0);
    list($template, $file, $original) = artexseo_block_template_file_snapshot($target);
    if (!$before || $before['origin'] !== 'theme_file' || $before['revision'] !== $wire['base_version'] ||
        $file['revision'] !== $before['revision'] || $patch['source_sha256'] !== $file['sha256']) {
        throw new DomainException('block_template_file_version_changed');
    }
    $desired = $patch['content'] ?? null;
    if (!is_string($desired) || !artexseo_block_template_update_valid($original, $desired)) {
        throw new DomainException('block_template_unsupported_edit');
    }
    $after_hash = hash('sha256', $desired);
    if ($after_hash !== $wire['target_version'] || $after_hash === $file['sha256']) {
        throw new DomainException('block_template_candidate_changed');
    }
    $id = wp_insert_post(wp_slash(array('post_type' => $target['kind'], 'post_status' => 'publish',
        'post_name' => $template->slug, 'post_title' => $template->title, 'post_excerpt' => $template->description,
        'post_author' => get_current_user_id(), 'post_content' => $desired, 'meta_input' => array('origin' => 'theme'))), true);
    if (is_wp_error($id) || $id < 1) {
        throw new RuntimeException('block_template_insert');
    }
    $target['post_id'] = (int) $id;
    try {
        $theme = wp_set_object_terms($id, get_stylesheet(), 'wp_theme');
        if (is_wp_error($theme) || count($theme) !== 1) {
            throw new RuntimeException('block_template_theme_term');
        }
        if ($target['kind'] === 'wp_template_part') {
            $area = $template->area ?: WP_TEMPLATE_PART_AREA_UNCATEGORIZED;
            if (is_wp_error(wp_set_object_terms($id, $area, 'wp_template_part_area'))) {
                throw new RuntimeException('block_template_part_area');
            }
        }
        $revision = wp_save_post_revision($id);
        clean_post_cache($id);
        $after = artexseo_block_template_current($target['kind'], $target['block_id'], $id);
        list(, $check) = artexseo_block_template_file_snapshot($target);
        if (!$after || $after['origin'] !== 'database' || $after['sha256'] !== $after_hash || $check['revision'] !== $file['revision'] ||
            !is_int($revision) || $revision < 1 || $after['native_revision_id'] !== $revision) {
            throw new DomainException('block_template_override_postcondition');
        }
        return array('target' => $target, 'before_version' => $file['revision'], 'after_version' => $after['revision'],
            'before_state_sha256' => $file['sha256'], 'after_state_sha256' => $after_hash, 'private_restore' => array('file' => $file));
    } catch (Throwable $error) {
        clean_post_cache($id);
        throw $error;
    }
}

function artexseo_block_template_restore_file(mysqli $db, array $wire, array $patch, array $parent, array $target): array {
    global $wpdb;
    if ($parent['target'] !== $target || $target['post_id'] < 1) {
        throw new DomainException('template_parent_changed');
    }
    $id = $target['post_id'];
    $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d FOR UPDATE", $id));
    if (!$row || $row['post_type'] !== $target['kind'] || $row['post_status'] !== 'publish' || $row['post_password'] !== '' ||
        (int) $row['post_author'] !== get_current_user_id()) {
        throw new DomainException('block_template_override_missing');
    }
    clean_post_cache($id);
    $before = artexseo_block_template_current($target['kind'], $target['block_id'], $id);
    list(, $file) = artexseo_block_template_file_snapshot($target);
    $frozen = $parent['private_restore']['file'];
    if (!$before || $before['revision'] !== $wire['base_version'] || $before['sha256'] !== $patch['source_sha256'] ||
        $before['sha256'] !== hash('sha256', $row['post_content']) || $file['revision'] !== $frozen['revision'] ||
        $file['sha256'] !== $wire['target_version']) {
        throw new DomainException('block_template_file_version_changed');
    }
    // Core's block template reader includes draft and trash. Moving the
    // generated override to its own archival slug restores file precedence
    // while preserving the row, content, native revisions and site theme link.
    $archive = 'artex-archived-' . $id;
    $saved = wp_update_post(array('ID' => $id, 'post_status' => 'draft', 'post_name' => $archive), true);
    if (is_wp_error($saved) || (int) $saved !== $id) {
        throw new RuntimeException('block_template_archive');
    }
    clean_post_cache($id);
    $after = artexseo_block_template_current($target['kind'], $target['block_id'], 0);
    $retained = get_post($id);
    $revision = get_post($before['native_revision_id']);
    if (!$after || $after['revision'] !== $file['revision'] || !$retained instanceof WP_Post ||
        $retained->post_status !== 'draft' || $retained->post_name !== $archive || $retained->post_content !== $row['post_content'] ||
        !$revision instanceof WP_Post || (int) $revision->post_parent !== $id) {
        throw new DomainException('block_template_archive_postcondition');
    }
    return array('target' => $target, 'before_version' => $before['revision'], 'after_version' => $after['revision'],
        'before_state_sha256' => $before['sha256'], 'after_state_sha256' => $file['sha256'], 'private_restore' => array());
}
