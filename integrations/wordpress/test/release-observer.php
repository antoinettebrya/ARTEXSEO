<?php

defined('ABSPATH') || exit;

// This disposable local site exercises Yoast's normal indexable writes.
add_filter('Yoast\\WP\\SEO\\should_index_indexables', '__return_true');

// Simulate process loss at the boundary between the committed receipt and
// the first post-processing attempt. Only the isolated fixture installs this.
add_filter('query', static function (string $sql): string {
    if (str_starts_with($sql, 'SELECT GET_LOCK(') && is_file(WP_CONTENT_DIR . '/artex-effects-hold')) {
        return 'SELECT 0';
    }
    return $sql;
});

add_action('transition_post_status', static function (string $new, string $old, WP_Post $post): void {
    if ($post->post_type === 'post' && str_starts_with($post->post_name, 'r504-')) {
        add_post_meta($post->ID, '_artex_fixture_transition', $old . ':' . $new);
    }
}, 10, 3);
add_action('save_post_post', static function (int $id, WP_Post $post, bool $update): void {
    if (str_starts_with($post->post_name, 'r504-')) {
        add_post_meta($id, '_artex_fixture_save', $update ? 'update' : 'insert');
    }
}, 10, 3);
add_action('wp_after_insert_post', static function (int $id, WP_Post $post): void {
    if ($post->post_type === 'post' && str_starts_with($post->post_name, 'r504-')) {
        add_post_meta($id, '_artex_fixture_after', $post->post_status);
    }
}, 10, 2);
