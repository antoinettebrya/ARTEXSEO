<?php

defined('ABSPATH') || exit;

function artexseo_release_managed_plain(string $text): bool {
    return trim($text) !== '' && preg_match('/[<>\[\]\x00-\x08\x0b\x0c\x0e-\x1f]/', $text) === 0;
}

function artexseo_release_managed_inline(string $text, bool $repair = false): bool {
    // Normalize only the two repairable missing-destination forms for shape
    // comparison. The original bytes remain bound to the signed source hash.
    if ($repair) {
        $text = str_replace(array('<a>', '<a href="">'), '<a href="/">', $text);
    }
    return strlen($text) <= 20000 && trim($text) !== '' &&
        preg_match('#^' . artexseo_release_rich_text() . '$#D', $text) === 1 && artexseo_release_rich_links($text);
}

function artexseo_release_managed_slot(string $name, string $raw, bool $repair): array {
    if ($repair) {
        if ($name === 'core/paragraph' && strlen($raw) <= 20100 &&
            preg_match('#^<!-- wp:paragraph -->\n<p>([^\n]+)</p>\n<!-- /wp:paragraph -->$#D', $raw, $paragraph) === 1 &&
            artexseo_release_managed_inline($paragraph[1], true)) {
            return array($name);
        }
        if ($name === 'core/heading' && strlen($raw) <= 20100 &&
            preg_match('#^<!-- wp:heading(?: \{"level":([1-6])\})? -->\n<h([1-6]) class="wp-block-heading">([^\n]+)</h\2>\n<!-- /wp:heading -->$#D',
                $raw, $heading) === 1 && ($heading[1] ?: '2') === $heading[2] && artexseo_release_managed_inline($heading[3], true)) {
            return array($name);
        }
        if ($name === 'core/image' && preg_match('#^(<!-- wp:image \{"id":([1-9][0-9]*),"sizeSlug":"([a-z0-9-]+)"\} -->\n' .
            '<figure class="wp-block-image size-\3"><img src="[^"<>\x00-\x20]+")' .
            '(?: alt="([^"<>\x00-\x1f]*)")?( class="wp-image-\2"/>)(?:<figcaption class="wp-element-caption">(.*?)</figcaption>)?' .
            '(</figure>\n<!-- /wp:image -->)$#Ds', $raw, $image, PREG_UNMATCHED_AS_NULL) === 1 &&
            strlen($image[4] ?? '') <= 2048 && ($image[6] === null || artexseo_release_managed_inline($image[6], true))) {
            return array($name, $image[1], $image[5], $image[7]);
        }
    }
    $editable = artexseo_release_rich_editable($name, $raw);
    if ($editable !== 0 && strlen($raw) <= 20100) {
        return array($name, $editable);
    }
    $list = $repair ? str_replace(array('<a>', '<a href="">'), '<a href="/">', $raw) : $raw;
    if ($name === 'core/list' && artexseo_release_rich_list($list)) {
        preg_match_all('#<!-- wp:list-item -->\n<li>(.*?)</li>\n<!-- /wp:list-item -->#s', $raw, $items);
        if (count($items[1]) <= 64 && !array_filter($items[1], static fn(string $item): bool => !artexseo_release_managed_inline($item, $repair))) {
            return array($name, str_starts_with($raw, '<!-- wp:list {'), count($items[1]));
        }
    }
    if ($name === 'core/image' && preg_match('#^(<!-- wp:image \{"id":([1-9][0-9]*),"sizeSlug":"([a-z0-9-]+)"\} -->\n' .
        '<figure class="wp-block-image size-\3"><img src="[^"<>\x00-\x20]+" alt=")([^"<>\x00-\x1f]*)(" class="wp-image-\2"/>)' .
        '(?:<figcaption class="wp-element-caption">(.*?)</figcaption>)?(</figure>\n<!-- /wp:image -->)$#Ds', $raw, $image,
        PREG_UNMATCHED_AS_NULL) === 1 && strlen($image[4]) <= 2048 &&
        ($image[6] === null || artexseo_release_managed_inline($image[6]))) {
        return array($name, $image[1], $image[5], $image[7]);
    }
    return array('protected', hash('sha256', $raw));
}

// A shape retains every separator, protected byte range and immutable block
// attribute. Editable fields do not contribute to shape equality.
function artexseo_release_managed_shape(string $body, bool $repair = false): ?array {
    if (strlen($body) > 120000 || str_contains($body, "\x00")) {
        return null;
    }
    if (artexseo_release_managed_plain($body)) {
        return array('plain');
    }
    $parser = new WP_Block_Parser();
    $parser->document = $body;
    $parser->offset = 0;
    $stack = $slots = array();
    $start = $end = $editable = 0;
    $registry = WP_Block_Type_Registry::get_instance();
    for ($n = 0; $n < 4096; $n++) {
        list($type, $name, , $offset, $length) = $parser->next_token();
        if ($type === 'no-more-tokens') {
            $tail = substr($body, $end);
            return !$stack && $editable > 0 && trim($tail) === '' ? array($slots, $tail) : null;
        }
        $supported_core = in_array($name, array('core/paragraph','core/heading','core/list','core/list-item','core/image','core/separator'), true);
        if ((!$supported_core && ($registry->get_registered($name)?->is_dynamic() ?? false)) || $name === 'core/shortcode' ||
            preg_match('#^(?:elementor|divi|fl-builder|bricks|oxygen)/#', $name) === 1) {
            return null;
        }
        $parser->offset = $offset + $length;
        if ($type === 'block-opener') {
            if (!$stack) {
                $start = $offset;
            }
            $stack[] = $name;
            continue;
        }
        if ($type === 'void-block') {
            if ($stack) {
                continue;
            }
            $start = $offset;
        } elseif ($type !== 'block-closer' || array_pop($stack) !== $name) {
            return null;
        }
        if ($stack) {
            continue;
        }
        $gap = substr($body, $end, $start - $end);
        if (trim($gap) !== '' || count($slots) >= 256) {
            return null;
        }
        $end = $parser->offset;
        $slot = artexseo_release_managed_slot($name, substr($body, $start, $end - $start), $repair);
        $editable += $slot[0] === 'protected' ? 0 : 1;
        $slots[] = array($gap, $slot);
    }
    return null;
}

function artexseo_release_managed_body_supported(int $id, string $body): bool {
    foreach (array('_elementor_edit_mode', '_fl_builder_enabled', '_et_pb_use_builder', '_bricks_page_content_2',
        'ct_builder_shortcodes') as $meta) {
        if (get_post_meta($id, $meta, true)) {
            return false;
        }
    }
    $template = get_page_template_slug($id);
    return (!$template || $template === 'default') && artexseo_release_managed_shape($body, true) !== null;
}

function artexseo_release_check_managed_body(array $wire, string $before): void {
    $repair = $wire['body']['contract_version'] === ARTEXSEO_MANAGED_BODY_REPAIR_CONTRACT;
    $shape = artexseo_release_managed_shape($before, $repair);
    if ($shape === null || !hash_equals(hash('sha256', $before), $wire['body']['source_content_sha256']) ||
        $shape !== artexseo_release_managed_shape($wire['fields']['content'], $repair)) {
        throw new DomainException('body_scope');
    }
}
