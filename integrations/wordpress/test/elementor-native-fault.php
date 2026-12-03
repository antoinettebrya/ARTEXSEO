<?php
// Disposable fixture only. Allow the real native document save to commit,
// then fail Elementor's actual resource generation until the next recovery.
add_action('elementor/element/before_parse_css', static function (): void {
    if (get_option('artexseo_fixture_elementor_css_unavailable')) {
        throw new RuntimeException('Isolated Elementor resource interruption');
    }
});
add_action('elementor/document/after_save', static function (): void {
    if (get_current_user_id() === 2) {
        $prior = (int) get_option('artexseo_fixture_elementor_native_saves', 0);
        update_option('artexseo_fixture_elementor_native_saves', $prior + 1, false);
    }
});
// Model an installed site's explicit PHP integration using the official
// Elementor front-end renderer. This is not a stock Core template widget.
add_filter('the_content', static function (string $content): string {
    $post = get_post();
    $library = (int) get_option('artexseo_fixture_elementor_library');
    if ($library <= 0 || !$post instanceof WP_Post || !is_main_query() || !in_the_loop() ||
        !in_array($post->post_name, array('native-shared-alpha', 'native-shared-beta', 'native-shared-discard'), true)) {
        return $content;
    }
    $library_html = \Elementor\Plugin::$instance->frontend->get_builder_content_for_display($library);
    return $post->post_name === 'native-shared-discard' ? $content : $content . $library_html;
}, 50);
