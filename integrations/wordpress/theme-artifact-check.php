<?php
declare(strict_types=1);

// This gate checks supported presentation-only PHP changes without including
// or executing their contents.
function artexseo_theme_static_check(array $sources): array {
    $functions = array_fill_keys(array(
        'abs', 'array_key_exists', 'array_merge', 'array_slice', 'count', 'implode',
        'in_array', 'max', 'min', 'round', 'sprintf', 'str_contains', 'strlen', 'strtolower', 'trim',
        '__', 'esc_attr', 'esc_attr__', 'esc_html', 'esc_html__', 'esc_url', 'get_bloginfo', 'get_body_class',
        'get_header', 'get_footer', 'get_sidebar', 'get_template_part', 'get_the_title',
        'get_the_excerpt', 'get_the_content', 'get_the_ID', 'get_the_post_thumbnail', 'get_permalink',
        'get_stylesheet_uri', 'get_stylesheet_directory_uri', 'get_template_directory_uri', 'get_theme_mod',
        'get_post_thumbnail_id', 'get_term_link', 'get_terms', 'get_category_link',
        'get_nav_menu_locations', 'get_search_form', 'has_post_thumbnail', 'have_posts', 'home_url',
        'is_archive', 'is_category', 'is_front_page', 'is_home', 'is_page', 'is_singular', 'is_wp_error',
        'language_attributes', 'post_class', 'sanitize_html_class', 'sanitize_key', 'the_content', 'the_excerpt',
        'the_ID', 'the_permalink', 'the_post', 'the_title', 'wp_body_open', 'wp_get_attachment_image',
        'wp_get_attachment_image_url', 'wp_head', 'wp_footer', 'wp_kses', 'wp_kses_post', 'wp_list_pages',
        'wp_nav_menu', 'wp_reset_postdata', 'wp_trim_words', 'wp_get_environment_type', 'get_stylesheet',
    ), true);
    $functions = array_change_key_case($functions, CASE_LOWER);
    $prohibited = array(T_EVAL, T_INCLUDE, T_INCLUDE_ONCE, T_REQUIRE, T_REQUIRE_ONCE, T_EXIT,
        T_HALT_COMPILER, T_GLOBAL, T_NAMESPACE, T_USE, T_CLASS, T_INTERFACE, T_TRAIT, T_ENUM,
        T_GOTO, T_YIELD, T_YIELD_FROM, T_DOLLAR_OPEN_CURLY_BRACES, T_CURLY_OPEN,
        T_NAME_QUALIFIED, T_NAME_RELATIVE, T_NEW, T_DOUBLE_COLON, T_AMPERSAND_FOLLOWED_BY_VAR_OR_VARARG);
    $tokens = array();
    $reasons = array();
    foreach ($sources as $name => $source) {
        if (!is_string($name) || !is_string($source) || strlen($source) > 196608 || str_contains($source, "\0")) {
            $reasons[] = array('file' => $name, 'line' => 1, 'reason' => 'source_limit');
            continue;
        }
        try {
            $tokens[$name] = array_values(array_filter(token_get_all($source, TOKEN_PARSE), static function ($token): bool {
                return !is_array($token) || !in_array($token[0], array(T_WHITESPACE, T_COMMENT, T_DOC_COMMENT), true);
            }));
        } catch (ParseError $e) {
            $reasons[] = array('file' => $name, 'line' => $e->getLine(), 'reason' => 'php_syntax');
        }
    }
    foreach ($tokens as $list) {
        foreach ($list as $i => $token) {
            $next = $list[$i + 1] ?? null;
            if (is_array($token) && $token[0] === T_FUNCTION && is_array($next) && $next[0] === T_STRING &&
                str_starts_with($next[1], 'artex_theme_')) {
                $functions[strtolower($next[1])] = true;
            }
        }
    }
    foreach ($tokens as $name => $list) {
        foreach ($list as $i => $token) {
            if (count($reasons) >= 30) {
                break 2;
            }
            $previous = $list[$i - 1] ?? null;
            $next = $list[$i + 1] ?? null;
            if ($token === '`' || $token === '$' || ($token === '(' && in_array($previous, array(')', ']', '}'), true))) {
                $reasons[] = array('file' => $name, 'line' => is_array($previous) ? $previous[2] : 1, 'reason' => 'dynamic_execution');
                continue;
            }
            if (!is_array($token)) {
                continue;
            }
            [$kind, $value, $line] = $token;
            $reason = '';
            if (in_array($kind, $prohibited, true)) {
                $reason = 'restricted_instruction';
            } elseif ($kind === T_VARIABLE && ($next === '(' || str_starts_with($value, '$_') ||
                in_array($value, array('$GLOBALS', '$wpdb', '$wp_filesystem', '$wp_filter', '$wp_roles', '$wp_object_cache'), true))) {
                $reason = 'restricted_variable';
            } elseif (in_array($kind, array(T_OBJECT_OPERATOR, T_NULLSAFE_OBJECT_OPERATOR), true) &&
                (!is_array($next) || $next[0] !== T_STRING ||
                    !in_array($next[1], array('have_posts', 'the_post', 'ID', 'post_title', 'post_name'), true))) {
                $reason = 'restricted_object_access';
            } elseif (in_array($kind, array(T_STRING, T_NAME_FULLY_QUALIFIED), true) && $next === '(') {
                $word = strtolower(ltrim($value, '\\'));
                if (!isset($functions[$word])) {
                    $reason = 'restricted_function';
                } elseif (in_array($word, array('get_header', 'get_footer', 'get_sidebar', 'get_template_part'), true)) {
                    $argument = $list[$i + 2] ?? null;
                    if ($argument !== ')' &&
                        (!is_array($argument) || $argument[0] !== T_CONSTANT_ENCAPSED_STRING ||
                        preg_match('#^[\x22\x27][a-z0-9_-]+(/[a-z0-9_-]+)*[\x22\x27]$#D', $argument[1]) !== 1)) {
                        $reason = 'restricted_template_reference';
                    }
                }
            }
            if ($reason !== '') {
                $reasons[] = array('file' => $name, 'line' => $line, 'reason' => $reason);
            }
        }
    }
    return $reasons;
}

if (PHP_SAPI === 'cli' && realpath($argv[0] ?? '') === __FILE__) {
    $sources = array();
    foreach (array_slice($argv, 1) as $path) {
        $body = is_file($path) ? file_get_contents($path, false, null, 0, 196609) : false;
        $sources[$path] = $body;
    }
    $issues = $sources === array() ? array(array('reason' => 'php_source_required')) : artexseo_theme_static_check($sources);
    echo json_encode(array('contract_version' => 'WordPressThemeStaticQA@1', 'status' => $issues === array() ? 'pass' : 'fail',
        'findings' => $issues), JSON_UNESCAPED_SLASHES) . PHP_EOL;
    exit($issues === array() ? 0 : 1);
}
