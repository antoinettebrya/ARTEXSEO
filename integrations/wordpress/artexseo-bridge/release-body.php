<?php

defined('ABSPATH') || exit;

const ARTEXSEO_BODY_CONTRACT = 'WordPressBody@1';

function artexseo_release_plain_body(string $body): bool {
    $text = '[^<>\[\]\x00]+';
    $paragraph = '<!-- wp:paragraph -->\n<p>' . $text . '</p>\n<!-- /wp:paragraph -->';
    $h2 = '<!-- wp:heading -->\n<h2 class="wp-block-heading">' . $text . '</h2>\n<!-- /wp:heading -->';
    $h3 = '<!-- wp:heading \{"level":3\} -->\n<h3 class="wp-block-heading">' . $text . '</h3>\n<!-- /wp:heading -->';
    $block = '(?:' . $paragraph . '|' . $h2 . '|' . $h3 . ')';
    return preg_match('#^' . $block . '(?:\n\n' . $block . ')*$#D', $body) === 1;
}

// Compare WordPress block ranges without reserializing preserved content.
// Each editable range is represented by its exact plain block type and level.
function artexseo_release_body_shape(string $body): ?array {
    if ($body === '' || strlen($body) > 120000 || str_contains($body, "\x00")) {
        return null;
    }
    $parser = new WP_Block_Parser();
    $parser->document = $body;
    $parser->offset = 0;
    $stack = array();
    $shape = array();
    $start = $end = $editable = $preserved = 0;
    for ($tokens = 0; $tokens < 4096; $tokens++) {
        list($type, $name, , $offset, $length) = $parser->next_token();
        if ($type === 'no-more-tokens') {
            $tail = substr($body, $end);
            if ($stack !== array() || $editable === 0 || $preserved === 0 || trim($tail) !== '') {
                return null;
            }
            $shape[] = $tail;
            return $shape;
        }
        $parser->offset = $offset + $length;
        if ($type === 'block-opener') {
            if ($stack === array()) {
                $start = $offset;
            }
            $stack[] = $name;
            continue;
        }
        if ($type === 'void-block' && $stack !== array()) {
            continue;
        }
        if ($type !== 'block-closer' || array_pop($stack) !== $name) {
            return null;
        }
        if ($stack !== array()) {
            continue;
        }
        $gap = substr($body, $end, $start - $end);
        $block = substr($body, $start, $parser->offset - $start);
        $end = $parser->offset;
        if (trim($gap) !== '') {
            return null;
        }
        if (in_array($name, array('core/list', 'core/image', 'core/separator'), true)) {
            $shape[] = array($gap, $name, $block);
            $preserved++;
        } elseif (in_array($name, array('core/paragraph', 'core/heading'), true) && artexseo_release_plain_body($block)) {
            $shape[] = array($gap, $name, str_starts_with($block, '<!-- wp:heading {"level":3} -->') ? 3 : 2);
            $editable++;
        } else {
            return null;
        }
    }
    return null;
}

function artexseo_release_check_body(array $wire, string $before): void {
    if (!array_key_exists('body', $wire)) {
        if (!artexseo_release_plain_body($before)) {
            throw new DomainException('body_scope');
        }
        return;
    }
    $shape = artexseo_release_body_shape($before);
    if ($shape === null || !hash_equals(hash('sha256', $before), $wire['body']['source_content_sha256']) ||
        $shape !== artexseo_release_body_shape($wire['fields']['content'])) {
        throw new DomainException('body_scope');
    }
}
