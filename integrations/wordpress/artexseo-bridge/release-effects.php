<?php

defined('ABSPATH') || exit;

function artexseo_release_effects_table(): string {
    global $wpdb;
    return $wpdb->prefix . 'artexseo_release_effects';
}

function artexseo_release_effects_upgrade(): void {
    global $wpdb;
    if (is_multisite()) {
        return;
    }
    if (get_option('artexseo_release_effects_schema') !== '1') {
        require_once ABSPATH . 'wp-admin/includes/upgrade.php';
        $table = artexseo_release_effects_table();
        dbDelta("CREATE TABLE $table (
            operation_id char(36) NOT NULL,
            before_post longtext NOT NULL,
            state tinyint unsigned NOT NULL DEFAULT 0,
            PRIMARY KEY  (operation_id),
            KEY pending (state,operation_id)
        ) ENGINE=InnoDB " . $wpdb->get_charset_collate() . ';');
        if ($wpdb->get_var($wpdb->prepare(
            'SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=%s', $table
        )) === 'InnoDB') {
            update_option('artexseo_release_effects_schema', '1', true);
        }
    }
    if (get_option('artexseo_release_effects_schema') === '1' && !wp_next_scheduled('artexseo_release_effects_tick')) {
        wp_schedule_event(time() + 60, 'artexseo_minute', 'artexseo_release_effects_tick');
    }
}

add_filter('cron_schedules', static function (array $schedules): array {
    $schedules['artexseo_minute'] = array('interval' => 60, 'display' => 'ARTEXSEO release post-processing');
    return $schedules;
});
add_action('init', 'artexseo_release_effects_upgrade', 5);
register_deactivation_hook(__DIR__ . '/artexseo-bridge.php', static function (): void {
    wp_clear_scheduled_hook('artexseo_release_effects_tick');
});

function artexseo_release_storage(): bool {
    global $wpdb;
    if (!artexseo_bridge_storage()) {
        return false;
    }
    $tables = array(artexseo_release_effects_table(), $wpdb->terms, $wpdb->term_taxonomy, $wpdb->term_relationships);
    $engines = $wpdb->get_col($wpdb->prepare(
        'SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME IN (%s,%s,%s,%s)', ...$tables
    ));
    return count($engines) === count($tables) && array_unique(array_map('strtolower', $engines)) === array('innodb');
}

function artexseo_release_default_category(mysqli $db, int $post): void {
    global $wpdb;
    $existing = artexseo_bridge_row($db, $wpdb->prepare(
        "SELECT tt.term_taxonomy_id FROM $wpdb->term_relationships tr JOIN $wpdb->term_taxonomy tt
         USING(term_taxonomy_id) WHERE tr.object_id=%d AND tt.taxonomy='category' LIMIT 1 FOR UPDATE", $post
    ));
    if ($existing) {
        return;
    }
    $term = artexseo_bridge_row($db, $wpdb->prepare(
        "SELECT tt.term_taxonomy_id FROM $wpdb->term_taxonomy tt JOIN $wpdb->terms t USING(term_id)
         WHERE tt.term_id=%d AND tt.taxonomy='category' FOR UPDATE", (int) get_option('default_category')
    ));
    if (!$term) {
        throw new DomainException('default_category_unavailable');
    }
    artexseo_bridge_query($db, $wpdb->prepare(
        "INSERT INTO $wpdb->term_relationships(object_id,term_taxonomy_id,term_order) VALUES(%d,%d,0)",
        $post, (int) $term['term_taxonomy_id']
    ));
}

function artexseo_release_effects_response(array $receipt, int $http_status = 200): WP_REST_Response|WP_Error {
    global $wpdb;
    $table = artexseo_release_effects_table();
    $state = $wpdb->get_var($wpdb->prepare("SELECT state FROM $table WHERE operation_id=%s", $receipt['release_id']));
    if ($wpdb->last_error !== '') {
        return artexseo_bridge_error('storage', 503);
    }
    if ($state !== null) {
        $receipt['post_processing'] = match ((int) $state) {
            2, 4 => 'complete',
            3 => 'hooks_uncertain',
            default => 'pending',
        };
    }
    return artexseo_bridge_uncached($receipt, $http_status);
}

// Core cache invalidation and recounts may be repeated. Once a third-party
// hook batch has started, a crash leaves it indeterminate and it is not replayed.
function artexseo_release_finish_effects(string $id): void {
    global $wpdb;
    $table = artexseo_release_effects_table();
    $receipts = artexseo_bridge_table();
    $lock = hash('sha256', DB_NAME . '/' . $table . '/' . $id);
    $locked = $wpdb->get_var($wpdb->prepare('SELECT GET_LOCK(%s,0)', $lock));
    if ((int) $locked !== 1) {
        return;
    }
    try {
        $pending = $wpdb->get_row($wpdb->prepare(
            "SELECT job.before_post,job.state,r.result FROM $table job JOIN $receipts r ON r.execution_id=job.operation_id
             WHERE job.operation_id=%s AND job.state IN (0,1)", $id
        ), ARRAY_A);
        if (!$pending) {
            return;
        }
        $receipt = json_decode($pending['result'], true, 24, JSON_THROW_ON_ERROR);
        $post_id = (int) $receipt['remote_object_id'];
        $revision_id = (int) $receipt['remote_revision_id'];
        artexseo_release_refresh_caches($post_id, $revision_id);
        $raw = $wpdb->get_row($wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d", $post_id), ARRAY_A);
        $revision = artexseo_release_revision($wpdb->dbh, $post_id, false);
        $featured = artexseo_release_media_contract($receipt['contract_version']) || $receipt['contract_version'] === ARTEXSEO_MANAGED_PUBLISH_CONTRACT ?
            artexseo_release_featured($wpdb->dbh, $post_id, false)[1] : null;
        if ((int) $pending['state'] === 1) {
            $state = 3;
        } elseif (!$raw || !hash_equals($receipt['remote_version'], artexseo_release_version($raw, $revision, $featured))) {
            // A newer edit owns the object now. Readback will expose the drift.
            $state = 4;
        } else {
            if ($wpdb->update($table, array('state' => 1), array('operation_id' => $id, 'state' => 0)) !== 1) {
                return;
            }
            $before = $pending['before_post'] === '' ? null :
                new WP_Post(json_decode($pending['before_post'], false, 24, JSON_THROW_ON_ERROR));
            artexseo_release_notify_hooks(new WP_Post((object) $raw), $before);
            artexseo_release_refresh_caches($post_id, $revision_id);
            $state = 2;
        }
        $wpdb->update($table, array('state' => $state), array('operation_id' => $id));
    } catch (Throwable $error) {
        // Keep the durable row retryable for repair, without restarting hooks.
        error_log('ARTEXSEO WordPress release post-processing incomplete for ' . $id);
    } finally {
        $wpdb->get_var($wpdb->prepare('SELECT RELEASE_LOCK(%s)', $lock));
    }
}

function artexseo_release_refresh_caches(int $post_id, int $revision_id): void {
    global $wpdb;
    wp_cache_delete($post_id, 'posts');
    clean_post_cache($post_id);
    if ($revision_id > 0) {
        clean_post_cache($revision_id);
    }
    $terms = $wpdb->get_results($wpdb->prepare(
        "SELECT tt.term_taxonomy_id,tt.taxonomy FROM $wpdb->term_relationships tr
         JOIN $wpdb->term_taxonomy tt USING(term_taxonomy_id) WHERE tr.object_id=%d", $post_id
    ), ARRAY_A);
    if ($wpdb->last_error !== '') {
        throw new RuntimeException('term_recount');
    }
    $by_taxonomy = array();
    foreach ($terms as $term) {
        $by_taxonomy[$term['taxonomy']][] = (int) $term['term_taxonomy_id'];
    }
    foreach ($by_taxonomy as $taxonomy => $ids) {
        if (taxonomy_exists($taxonomy)) {
            wp_update_term_count_now($ids, $taxonomy);
        }
    }
    wp_cache_delete(_count_posts_cache_key('post'), 'counts');
    wp_cache_delete(_count_posts_cache_key('page'), 'counts');
}

function artexseo_release_notify_hooks(WP_Post $post, ?WP_Post $before): void {
    $id = $post->ID;
    // The approved revision already exists in the committed content transaction.
    $keep_revision = static function (bool $changed, WP_Post $last, WP_Post $candidate) use ($id): bool {
        return (int) $candidate->ID === (int) $id ? false : $changed;
    };
    add_filter('wp_save_post_revision_post_has_changed', $keep_revision, PHP_INT_MAX, 3);
    try {
        wp_transition_post_status($post->post_status, $before?->post_status ?? 'new', $post);
        if ($before !== null) {
            do_action('edit_post_' . $post->post_type, $id, $post);
            do_action('edit_post', $id, $post);
            do_action('post_updated', $id, $post, $before);
        }
        $update = $before !== null;
        do_action('save_post_' . $post->post_type, $id, $post, $update);
        do_action('save_post', $id, $post, $update);
        do_action('wp_insert_post', $id, $post, $update);
        wp_after_insert_post($post, $update, $before);
    } finally {
        remove_filter('wp_save_post_revision_post_has_changed', $keep_revision, PHP_INT_MAX);
    }
}

add_action('artexseo_release_effects_tick', static function (): void {
    global $wpdb;
    $table = artexseo_release_effects_table();
    // Rotate the first candidate to keep a persistently unavailable object
    // from excluding other committed operations from a tick.
    $cursor = (string) get_option('artexseo_release_effects_cursor', '');
    $ids = $wpdb->get_col($wpdb->prepare(
        "SELECT operation_id FROM $table WHERE state IN (0,1)
         ORDER BY operation_id<=%s,operation_id LIMIT 16", $cursor
    ));
    foreach ($ids as $id) {
        artexseo_release_finish_effects($id);
    }
    if ($ids) {
        update_option('artexseo_release_effects_cursor', end($ids), false);
    }
});
