<?php

defined('ABSPATH') || exit;

const ARTEXSEO_MEDIA_BODY_CONTRACT = 'WordPressBody@2';
const ARTEXSEO_MEDIA_PUBLISH_CONTRACT = 'WordPressPublish@2';
const ARTEXSEO_MEDIA_DRAFT_CONTRACT = 'WordPressDraft@2';

function artexseo_release_media_contract(string $contract): bool {
    return in_array($contract, array(ARTEXSEO_MEDIA_DRAFT_CONTRACT, ARTEXSEO_MEDIA_PUBLISH_CONTRACT), true);
}

function artexseo_release_has_media(array $wire): bool {
    $contract = $wire['contract_version'] ?? null;
    return is_string($contract) && (artexseo_release_media_contract($contract) ||
        $contract === ARTEXSEO_SEO_PUBLISH_CONTRACT && array_key_exists('media', $wire));
}

function artexseo_release_contracts(): array {
    return array(ARTEXSEO_PUBLISH_CONTRACT, ARTEXSEO_DRAFT_CONTRACT, ARTEXSEO_MEDIA_PUBLISH_CONTRACT, ARTEXSEO_MEDIA_DRAFT_CONTRACT,
        ARTEXSEO_MANAGED_PUBLISH_CONTRACT, ARTEXSEO_SEO_PUBLISH_CONTRACT);
}

function artexseo_release_featured(mysqli $db, int $post, bool $lock): array {
    global $wpdb;
    $found = artexseo_bridge_query($db, $wpdb->prepare("SELECT meta_id,meta_value FROM $wpdb->postmeta
        WHERE post_id=%d AND meta_key='_thumbnail_id'" . ($lock ? ' FOR UPDATE' : ''), $post));
    if (!$found instanceof mysqli_result || $found->num_rows > 1) {
        throw new DomainException('featured_media_changed');
    }
    $row = $found->fetch_assoc() ?? array();
    $found->free();
    // Core uses -1 or absence for no thumbnail and exposes zero in REST.
    if ($row && !preg_match('/^(?:-1|0|[1-9][0-9]*)$/D', $row['meta_value'])) {
        throw new DomainException('featured_media_changed');
    }
    return array((int) ($row['meta_id'] ?? 0), max(0, (int) ($row['meta_value'] ?? 0)));
}

function artexseo_release_set_featured(mysqli $db, int $post, int $metadata, int $featured): void {
    global $wpdb;
    if ($metadata > 0 && $featured === 0) {
        artexseo_bridge_query($db, $wpdb->prepare("DELETE FROM $wpdb->postmeta WHERE meta_id=%d", $metadata));
    } elseif ($metadata > 0) {
        artexseo_bridge_query($db, $wpdb->prepare("UPDATE $wpdb->postmeta SET meta_value=%s WHERE meta_id=%d", (string) $featured, $metadata));
    } elseif ($featured > 0) {
        artexseo_bridge_query($db, $wpdb->prepare("INSERT INTO $wpdb->postmeta(post_id,meta_key,meta_value)
            VALUES(%d,'_thumbnail_id',%s)", $post, (string) $featured));
    }
}

// Scope every referenced receipt to this exact approval, manifest and article.
function artexseo_release_media_assets(mysqli $db, array $wire, array $grant): array {
    global $wpdb;
    $table = artexseo_bridge_table();
    $ids = $wire['media']['media_operation_ids'];
    sort($ids);
    $assets = array();
    $slots = array();
    foreach ($ids as $id) {
        $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT owner_id,result FROM $table WHERE execution_id=%s FOR UPDATE", $id));
        $r = $row ? json_decode($row['result'], true, 24, JSON_THROW_ON_ERROR) : array();
        if (!$r || ($r['contract_version'] ?? '') !== ARTEXSEO_MEDIA_CONTRACT || ($r['state'] ?? '') !== 'complete' ||
            (int) $row['owner_id'] !== get_current_user_id() || $r['user_id'] !== get_current_user_id() ||
            $r['media_operation_id'] !== $id || $r['site_id'] !== $grant['site_id'] ||
            $r['remote_site_identity'] !== $grant['remote_site_identity'] || $r['path'] !== $wire['path'] ||
            $r['task_id'] !== $grant['task_id'] || $r['approval_id'] !== $grant['approval_id'] ||
            ($r['topic_admission_id'] ?? '') !== ($grant['topic_admission_id'] ?? '') ||
            $r['approval_version'] !== $grant['approval_version'] || $r['connection_id'] !== $grant['connection_id'] ||
            $r['connection_revision'] !== $grant['connection_revision'] || $r['capability_version'] !== $grant['capability_version'] ||
            $r['manifest_sha256'] !== $wire['media']['manifest_sha256'] || isset($slots[$r['asset_id']]) ||
            isset($assets[$r['attachment_id']]) || !artexseo_media_valid_url($r['source_url'])) {
            throw new DomainException('media_manifest');
        }
        $attachment = $r['attachment_id'];
        $post = artexseo_bridge_row($db, $wpdb->prepare("SELECT post_author,post_type,post_mime_type,post_status
            FROM $wpdb->posts WHERE ID=%d FOR UPDATE", $attachment));
        $meta = artexseo_bridge_row($db, $wpdb->prepare("SELECT meta_value FROM $wpdb->postmeta
            WHERE post_id=%d AND meta_key='_wp_attachment_image_alt' FOR UPDATE", $attachment));
        $path = get_attached_file($attachment, true);
        if (!$post || !$meta || (int) $post['post_author'] !== get_current_user_id() || $post['post_type'] !== 'attachment' ||
            $post['post_mime_type'] !== 'image/webp' || $post['post_status'] !== 'inherit' || $meta['meta_value'] !== $r['alt'] ||
            wp_get_attachment_url($attachment) !== $r['source_url'] || !is_string($path) ||
            basename($path) !== $id . '.webp' || !artexseo_media_matches_file($path, $r['byte_size'], $r['asset_sha256'])) {
            throw new DomainException('media_changed');
        }
        $slots[$r['asset_id']] = true;
        $assets[$attachment] = $r;
    }
    return $assets;
}

// Raw ranges include preceding whitespace. This mirrors the legacy fixed
// slots without interpreting or rewriting existing protected markup.
function artexseo_release_rich_blocks(string $body): ?array {
    if ($body === '' || strlen($body) > 120000 || str_contains($body, "\x00")) {
        return null;
    }
    $parser = new WP_Block_Parser();
    $parser->document = $body;
    $parser->offset = 0;
    $stack = $blocks = array();
    $start = $end = 0;
    for ($n = 0; $n < 4096; $n++) {
        list($type, $name, , $offset, $length) = $parser->next_token();
        if ($type === 'no-more-tokens') {
            $tail = substr($body, $end);
            return $stack === array() && $blocks !== array() && trim($tail) === '' ? array($blocks, $tail) : null;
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
        if ($stack === array()) {
            $gap = substr($body, $end, $start - $end);
            if (trim($gap) !== '') {
                return null;
            }
            $end = $parser->offset;
            $blocks[] = array($name, substr($body, $start, $end - $start), $gap);
        }
    }
    return null;
}

function artexseo_release_rich_text(): string {
    $plain = '[^<>\[\]\x00-\x1f]++';
    $path = '/(?!/)[^"<>\x00-\x20]*';
    $formatted = '(?:<strong>' . $plain . '</strong>|<em>' . $plain . '</em>)';
    $anchor = '<a href="(?:' . $path . ')">(?:' . $plain . '|' . $formatted . ')+</a>';
    return '(?:' . $plain . '|' . $formatted . '|' . $anchor . ')+';
}

function artexseo_release_rich_links(string $raw): bool {
    preg_match_all('#<a href="([^"]+)">#', $raw, $links);
    foreach ($links[1] as $escaped) {
        $path = html_entity_decode($escaped, ENT_QUOTES | ENT_HTML5, 'UTF-8');
        if (strlen($path) > 256 || !str_starts_with($path, '/') || str_contains($path, '//') ||
            strpbrk($path, '?#%\\') !== false || preg_match('#(?:^|/)\.{1,2}(?:/|$)|[\s\p{Cc}]#u', $path) !== 0) {
            return false;
        }
    }
    return true;
}

function artexseo_release_rich_editable(string $name, string $raw): int {
    if (!artexseo_release_rich_links($raw)) {
        return 0;
    }
    $text = artexseo_release_rich_text();
    if ($name === 'core/paragraph' &&
        preg_match('#^<!-- wp:paragraph -->\n<p>' . $text . '</p>\n<!-- /wp:paragraph -->$#D', $raw) === 1) {
        return 1;
    }
    if ($name !== 'core/heading') {
        return 0;
    }
    if (preg_match('#^<!-- wp:heading -->\n<h2 class="wp-block-heading">' . $text . '</h2>\n<!-- /wp:heading -->$#D', $raw) === 1) {
        return 2;
    }
    if (preg_match('#^<!-- wp:heading \{"level":3\} -->\n<h3 class="wp-block-heading">' . $text . '</h3>\n<!-- /wp:heading -->$#D', $raw) === 1) {
        return 3;
    }
    return 0;
}

function artexseo_release_rich_list(string $raw): bool {
    if (!artexseo_release_rich_links($raw)) {
        return false;
    }
    $item = '<!-- wp:list-item -->\n<li>' . artexseo_release_rich_text() . '</li>\n<!-- /wp:list-item -->';
    foreach (array('ul' => '', 'ol' => ' {"ordered":true}') as $tag => $attributes) {
        if (preg_match('#^<!-- wp:list' . preg_quote($attributes, '#') . ' -->\n<' . $tag .
            ' class="wp-block-list">\n' . $item . '(?:\n' . $item . ')*\n</' . $tag . '>\n<!-- /wp:list -->$#D', $raw) === 1) {
            return true;
        }
    }
    return false;
}

function artexseo_release_rich_image(string $raw, array $assets): int {
    if (preg_match('#^<!-- wp:image \{"id":([1-9][0-9]*),"sizeSlug":"full"\} -->\n' .
        '<figure class="wp-block-image size-full"><img src="([^"]+)" alt="([^"]*)" class="wp-image-\1"/></figure>' .
        '\n<!-- /wp:image -->$#D', $raw, $matches) !== 1) {
        return 0;
    }
    $attachment = (int) $matches[1];
    $asset = $assets[$attachment] ?? null;
    if (!$asset || $asset['source_url'] !== html_entity_decode($matches[2], ENT_QUOTES | ENT_HTML5, 'UTF-8') ||
        $asset['alt'] !== html_entity_decode($matches[3], ENT_QUOTES | ENT_HTML5, 'UTF-8')) {
        return 0;
    }
    return $attachment;
}

function artexseo_release_check_rich_body(array $wire, string $before, array $assets, int $old_featured): void {
    if (!hash_equals(hash('sha256', $before), $wire['body']['source_content_sha256'])) {
        throw new DomainException('body_scope');
    }
    $action = $wire['grant']['allowed_action'];
    // A restore must exactly match the parent receipt's before hash. Older
    // imported media references in that original body keep their ownership.
    if ($action === 'restore_release_update') {
        return;
    }
    $featured = $wire['fields']['featured_media'];
    $used = array();
    if ($featured > 0 && isset($assets[$featured])) {
        $used[$featured] = true;
    } elseif ($featured !== 0 && $featured !== $old_featured) {
        throw new DomainException('featured_media_scope');
    }
    $after = artexseo_release_rich_blocks($wire['fields']['content']);
    $preserve = $before !== '' && !artexseo_release_plain_body($before);
    $original = $preserve ? artexseo_release_rich_blocks($before) : null;
    if ($after === null || $preserve && ($original === null || $original[1] !== $after[1])) {
        throw new DomainException('body_scope');
    }
    $index = $editable = 0;
    foreach ($after[0] as $block) {
        list($name, $raw, $gap) = $block;
        $old = $original[0][$index] ?? null;
        if ($old !== null && $old === $block && in_array($name, array('core/list', 'core/image', 'core/separator'), true)) {
            $attachment = $name === 'core/image' ? artexseo_release_rich_image($raw, $assets) : 0;
            if ($attachment > 0) {
                $used[$attachment] = true;
            }
            $index++;
            continue;
        }
        $attachment = $name === 'core/image' ? artexseo_release_rich_image($raw, $assets) : 0;
        if ($attachment > 0) {
            $used[$attachment] = true;
            continue;
        }
        $level = artexseo_release_rich_editable($name, $raw);
        if ($level > 0 && (!$preserve || $old !== null && $old[0] === $name && $old[2] === $gap &&
            artexseo_release_rich_editable($old[0], $old[1]) === $level)) {
            $index++;
            $editable++;
            continue;
        }
        if (!$preserve && $name === 'core/list' && artexseo_release_rich_list($raw)) {
            continue;
        }
        throw new DomainException('body_scope');
    }
    if ($editable < 1 || $preserve && $index !== count($original[0]) || count($used) !== count($assets)) {
        throw new DomainException('media_manifest');
    }
}
