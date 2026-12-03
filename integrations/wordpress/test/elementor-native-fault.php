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
add_filter('rest_request_after_callbacks', static function ($result, array $handler, WP_REST_Request $request) {
    if ($request->get_method() === 'POST' && preg_match('#/template-deployments/elementor/[0-9]+/preflight$#', $request->get_route())) {
        update_option('artexseo_fixture_elementor_preflight_saved_count', (int) get_option('artexseo_fixture_elementor_native_saves', 0), false);
    }
    return $result;
}, 10, 3);

add_action('template_redirect', static function (): void {
    $fault = get_option('artexseo_fixture_elementor_runtime_fault');
    if (wp_get_environment_type() !== 'local' || !is_array($fault) || !is_page($fault['object'])) {
        return;
    }
    $current = artexseo_elementor_snapshot($fault['object'])['snapshot']['source_hash'];
    if (hash_equals($fault['original'], $current)) {
        // Save a real original response. Native document and receipt reads
        // continue reaching WordPress when this public response stays cached.
        ob_start(static function (string $html): string {
            if (http_response_code() === 200 && strlen($html) <= 512000 && str_contains($html, 'elementor-element-caab002')) {
                update_option('artexseo_fixture_elementor_cached_public', $html, false);
            }
            return $html;
        });
        return;
    }
    if (($fault['short'] ?? false) && get_option('artexseo_fixture_elementor_runtime_public_fault')) {
        return;
    }
    $cached = get_option('artexseo_fixture_elementor_cached_public');
    if (!is_string($cached) || $cached === '') {
        status_header(503);
        exit;
    }
    update_option('artexseo_fixture_elementor_runtime_public_fault', 1, false);
    status_header(200);
    nocache_headers();
    header('Content-Type: text/html; charset=UTF-8');
    echo $cached;
    exit;
});
