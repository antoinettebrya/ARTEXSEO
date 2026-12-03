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
