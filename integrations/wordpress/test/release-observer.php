<?php

defined('ABSPATH') || exit;

add_filter('intermediate_image_sizes_advanced', static function (array $sizes): array {
    if (is_file(WP_CONTENT_DIR . '/artex-media-hold')) {
        throw new RuntimeException('Fixture interrupted after media attachment commit');
    }
    return $sizes;
});

// This disposable local site exercises Yoast's normal indexable writes.
add_filter('Yoast\\WP\\SEO\\should_index_indexables', '__return_true');

// Exercise the theme's semantic body wrapper without the default CSS markers.
add_filter('render_block_core/post-content', static function (string $markup): string {
    if (!is_singular('post') || get_post_field('post_name', get_queried_object_id()) !== 'r602-release') {
        return $markup;
    }
    $html = new WP_HTML_Tag_Processor($markup);
    if ($html->next_tag(array('class_name' => 'wp-block-post-content'))) {
        $html->remove_class('wp-block-post-content');
        $html->remove_class('entry-content');
        $html->set_attribute('itemprop', 'articleBody');
        return $html->get_updated_html();
    }
    return $markup;
});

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
