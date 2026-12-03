<?php

defined('ABSPATH') || exit;

function artexseo_block_template_operator(): bool {
    return defined('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED') && ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED === true &&
        current_user_can('artexseo_deploy_block_templates');
}

function artexseo_block_template_rules(): array {
    if (!artexseo_block_template_operator() || !defined('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS')) {
        return array();
    }
    $rules = ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS;
    if (!is_array($rules) || !array_is_list($rules) || count($rules) > 32) {
        return array();
    }
    foreach ($rules as $rule) {
        if (!is_array($rule) || !artexseo_bridge_keys($rule, array('kind','block_id'), array('create_override')) ||
            !in_array($rule['kind'], array('wp_template','wp_template_part'), true) || !is_string($rule['block_id']) ||
            !artexseo_block_template_slug($rule['block_id']) || array_key_exists('create_override', $rule) && !is_bool($rule['create_override'])) {
            return array();
        }
    }
    return $rules;
}

function artexseo_block_template_directory(): array {
    if (!artexseo_block_template_operator() || !defined('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DIRECTORY')) {
        return array();
    }
    if (defined('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS') && ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS !== array() &&
        artexseo_block_template_rules() === array()) {
        return array();
    }
    $scope = ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DIRECTORY;
    if (!is_array($scope) || !artexseo_bridge_keys($scope, array('theme','kinds','create_override')) ||
        !is_string($scope['theme']) || $scope['theme'] !== get_stylesheet() ||
        !is_bool($scope['create_override']) || !is_array($scope['kinds']) ||
        !array_is_list($scope['kinds']) || count($scope['kinds']) < 1 || count($scope['kinds']) > 2 ||
        array_filter($scope['kinds'], static fn(mixed $kind): bool => !in_array($kind, array('wp_template','wp_template_part'), true)) ||
        count(array_unique($scope['kinds'])) !== count($scope['kinds'])) {
        return array();
    }
    $kinds = $scope['kinds'];
    sort($kinds, SORT_STRING);
    return array('theme' => $scope['theme'], 'kinds' => $kinds, 'create_override' => $scope['create_override']);
}

function artexseo_block_template_slug(string $block): bool {
    $prefix = get_stylesheet() . '//';
    return str_starts_with($block, $prefix) && preg_match('/^[a-z0-9][a-z0-9_-]{0,95}$/D', substr($block, strlen($prefix))) === 1;
}

function artexseo_block_template_deployment_enabled(): bool {
    return current_theme_supports('block-templates') &&
        (artexseo_block_template_rules() !== array() || artexseo_block_template_directory() !== array());
}

function artexseo_block_template_deployment_proof(): string {
    $targets = artexseo_block_template_rules();
    $directory = artexseo_block_template_directory();
    return hash('sha256', wp_json_encode($directory ? array('targets' => $targets, 'directory' => $directory) : $targets));
}

function artexseo_block_template_rule(string $kind, string $block): array {
    $rules = array_values(array_filter(artexseo_block_template_rules(),
        static fn(array $rule): bool => $rule['kind'] === $kind && $rule['block_id'] === $block));
    if ($rules) {
        return count($rules) === 1 ? $rules[0] : array();
    }
    $directory = artexseo_block_template_directory();
    if (!$directory || !in_array($kind, $directory['kinds'], true) || !artexseo_block_template_slug($block)) {
        return array();
    }
    return array('kind' => $kind, 'block_id' => $block, 'create_override' => $directory['create_override']);
}

function artexseo_block_template_supported(string $name): bool {
    return in_array($name, array('core/group','core/columns','core/column','core/paragraph','core/heading','core/separator',
        'core/list','core/list-item','core/buttons','core/button'), true);
}

// Capture complete literal spans for any opaque subtree, including comment
// attributes and child blocks. Structural edits cannot rewrite those bytes.
function artexseo_block_template_protected(string $content): ?array {
    if ($content === '' || strlen($content) > 120000 || preg_match('//u', $content) !== 1 || str_contains($content, "\x00")) {
        return null;
    }
    $parser = new WP_Block_Parser();
    $parser->document = $content;
    $parser->offset = 0;
    $stack = $saved = array();
    $depth = 0;
    for ($i = 0; $i < 2048; $i++) {
        list($type, $name, , $offset, $length) = $parser->next_token();
        if ($type === 'no-more-tokens') {
            return $stack ? null : $saved;
        }
        $parser->offset = $offset + $length;
        if ($type === 'block-opener') {
            if (count($stack) >= 32) {
                return null;
            }
            $opaque = !artexseo_block_template_supported($name);
            $stack[] = array($name, $offset, $opaque);
            $depth += (int) $opaque;
        } elseif ($type === 'block-closer') {
            $open = array_pop($stack);
            if (!$open || $open[0] !== $name) {
                return null;
            }
            if ($open[2] && --$depth === 0) {
                $saved[] = hash('sha256', substr($content, $open[1], $parser->offset - $open[1]));
            }
        } elseif ($type === 'void-block' && $depth === 0 && !artexseo_block_template_supported($name)) {
            $saved[] = hash('sha256', substr($content, $offset, $length));
        }
    }
    return null;
}

function artexseo_block_template_attribute_allowed(string $key, mixed $value, string $name): bool {
    return match ($key) {
        'align' => in_array($value, array('wide','full','left','center','right'), true),
        'className' => is_string($value) && preg_match('/^[a-zA-Z0-9 _-]{1,100}$/D', $value) === 1,
        'level' => $name === 'core/heading' && is_int($value) && $value >= 1 && $value <= 6,
        'ordered' => $name === 'core/list' && is_bool($value),
        'tagName' => $name === 'core/group' && in_array($value, array('div','main','header','footer','section','article','aside'), true),
        'layout' => in_array($name, array('core/group','core/buttons'), true) && is_array($value) && $value !== array() &&
            array_diff_key($value, array_fill_keys(array('type','orientation','justifyContent','flexWrap'), true)) === array() &&
            (!isset($value['type']) || in_array($value['type'], array('default','constrained','flex','flow'), true)) &&
            (!isset($value['orientation']) || in_array($value['orientation'], array('horizontal','vertical'), true)) &&
            (!isset($value['justifyContent']) || in_array($value['justifyContent'], array('left','center','right','space-between'), true)) &&
            (!isset($value['flexWrap']) || in_array($value['flexWrap'], array('wrap','nowrap'), true)),
        default => false,
    };
}

function artexseo_block_template_frozen_attributes(array $attrs, string $name): array {
    return array_filter($attrs, static fn(mixed $value, string $key): bool =>
        !artexseo_block_template_attribute_allowed($key, $value, $name), ARRAY_FILTER_USE_BOTH);
}

function artexseo_block_template_html_projection(string $html): array {
    $tags = new WP_HTML_Tag_Processor($html);
    $frozen = array();
    $offset = 0;
    while ($tags->next_tag()) {
        $tag = $tags->get_tag();
        foreach ($tags->get_attribute_names_with_prefix('') ?? array() as $key) {
            $value = $tags->get_attribute($key);
            if (is_string($value) && (($key === 'class' && preg_match('/^[a-zA-Z0-9 _-]{1,160}$/D', $value) === 1) ||
                ($key === 'href' && $tag === 'A' && artexseo_template_safe_path($value)))) {
                continue;
            }
            // Keep complete existing values at their original block/tag
            // location. KSES validates the separately projected mutable HTML.
            $frozen[$offset][$tag][$key] = $value;
            $tags->remove_attribute($key);
        }
        $offset++;
    }
    // The tag processor leaves whitespace where an attribute was removed.
    // Normalize only this validation copy, which is never written back.
    $projected = $frozen ? preg_replace('/[ \t\r\n]+>/', '>', $tags->get_updated_html()) : $html;
    return array($projected, $frozen);
}

function artexseo_block_template_markup(string $html): bool {
    $allowed = array_fill_keys(array('div','main','header','footer','section','article','aside','p','h1','h2','h3','h4','h5','h6',
        'ol','ul','li','hr','span','strong','em','br'), array('class' => true));
    $allowed['a'] = array('class' => true, 'href' => true);
    if (wp_kses($html, $allowed, array('https')) !== $html || str_contains($html, '<!--') || str_contains($html, '[') || str_contains($html, ']')) {
        return false;
    }
    $tags = new WP_HTML_Tag_Processor($html);
    while ($tags->next_tag()) {
        $class = $tags->get_attribute('class');
        if ($class !== null && (!is_string($class) || preg_match('/^[a-zA-Z0-9 _-]{1,160}$/D', $class) !== 1)) {
            return false;
        }
        $href = $tags->get_attribute('href');
        if ($href !== null && (!is_string($href) || !artexseo_template_safe_path($href))) {
            return false;
        }
    }
    return true;
}

function artexseo_block_template_static(array $nodes, int &$count, array &$frozen, string $parent, bool $candidate): bool {
    $ordinal = 0;
    foreach ($nodes as $block) {
        if (++$count > 256) {
            return false;
        }
        $name = $block['blockName'];
        if ($name === null) {
            if ($candidate && trim($block['innerHTML']) !== '') {
                return false;
            }
            continue;
        }
        $path = $parent . '/' . $ordinal++;
        if (!artexseo_block_template_supported($name)) {
            continue;
        }
        [$html, $existing_markup] = artexseo_block_template_html_projection($block['innerHTML']);
        $attrs = artexseo_block_template_frozen_attributes($block['attrs'], $name);
        if ($attrs || $existing_markup) {
            $frozen[$path] = array($name, $attrs, $existing_markup);
        }
        if (($candidate && !artexseo_block_template_markup($html)) ||
            !artexseo_block_template_static($block['innerBlocks'], $count, $frozen, $path, $candidate)) {
            return false;
        }
    }
    return true;
}

function artexseo_block_template_update_valid(string $before, string $after): bool {
    $old = artexseo_block_template_protected($before);
    if ($old === null || $old !== artexseo_block_template_protected($after)) {
        return false;
    }
    $before_count = $after_count = 0;
    $before_attrs = $after_attrs = array();
    return artexseo_block_template_static(parse_blocks($before), $before_count, $before_attrs, '', false) &&
        artexseo_block_template_static(parse_blocks($after), $after_count, $after_attrs, '', true) &&
        $before_attrs === $after_attrs;
}

function artexseo_block_template_current(string $kind, string $block, int $post): array {
    $effective = get_block_template($block, $kind);
    if (!$effective instanceof WP_Block_Template || (int) $effective->wp_id !== $post || $effective->theme !== get_stylesheet()) {
        return array();
    }
    return artexseo_template_effective(artexseo_template_block_source($effective, $kind === 'wp_template' ? 'root' : 'part'), $effective->content);
}

function artexseo_block_template_lock(mysqli $db, array $patch): string {
    global $wpdb;
    if (!is_string($patch['block_id'] ?? null) || !artexseo_block_template_slug($patch['block_id']) ||
        !in_array($patch['kind'] ?? '', array('wp_template','wp_template_part'), true)) {
        throw new DomainException('block_template_scope');
    }
    $name = hash('sha256', DB_NAME . '/' . $wpdb->posts . '/' . $patch['kind'] . '/' . $patch['block_id']);
    $row = artexseo_bridge_row($db, $wpdb->prepare('SELECT GET_LOCK(%s,0) AS held', $name));
    if ((int) ($row['held'] ?? 0) !== 1) {
        throw new RuntimeException('block_template_busy');
    }
    return $name;
}

function artexseo_block_template_deployment_apply(mysqli $db, array $wire, array $patch, ?array $parent): array {
    global $wpdb;
    if (!artexseo_bridge_keys($patch, array('kind','block_id','post_id','source_sha256'), $parent === null ? array('content') : array()) ||
        !is_string($patch['block_id']) || !artexseo_block_template_slug($patch['block_id']) ||
        !is_int($patch['post_id']) || $patch['post_id'] < 0 || !artexseo_bridge_hash($patch['source_sha256']) ||
        !in_array($patch['kind'], array('wp_template','wp_template_part'), true)) {
        throw new DomainException('block_template_scope');
    }
    $target = array('kind' => $patch['kind'], 'block_id' => $patch['block_id'], 'post_id' => $patch['post_id']);
    $rule = artexseo_block_template_rule($target['kind'], $target['block_id']);
    if (!$rule) {
        throw new DomainException('block_template_scope');
    }
    $file_restore = $parent !== null && isset($parent['private_restore']['file']);
    if ($target['post_id'] === 0 || $file_restore) {
        if (($rule['create_override'] ?? false) !== true || $target['post_id'] === 0 && $parent !== null) {
            throw new DomainException('block_template_file_scope');
        }
        return $file_restore ? artexseo_block_template_restore_file($db, $wire, $patch, $parent, $target) :
            artexseo_block_template_create_override($wire, $patch, $target);
    }
    $id = $target['post_id'];
    $row = artexseo_bridge_row($db, $wpdb->prepare("SELECT * FROM $wpdb->posts WHERE ID=%d FOR UPDATE", $id));
    if (!$row || $row['post_type'] !== $target['kind'] || $row['post_status'] !== 'publish' || $row['post_password'] !== '' ||
        !post_type_supports($target['kind'], 'revisions')) {
        throw new DomainException('block_template_missing');
    }
    clean_post_cache($id);
    $before = artexseo_block_template_current($target['kind'], $target['block_id'], $id);
    $before_hash = hash('sha256', $row['post_content']);
    if (!$before || $before['revision'] !== $wire['base_version'] || $before['sha256'] !== $before_hash || $patch['source_sha256'] !== $before_hash) {
        throw new DomainException('block_template_version_changed');
    }
    if ($parent === null) {
        $desired = $patch['content'] ?? null;
        if (!is_string($desired) || !artexseo_block_template_update_valid($row['post_content'], $desired)) {
            throw new DomainException('block_template_unsupported_edit');
        }
    } else {
        $desired = $parent['private_restore']['content'] ?? null;
        if ($parent['target'] !== $target || !is_string($desired) || hash('sha256', $desired) !== $parent['before_state_sha256']) {
            throw new DomainException('template_parent_changed');
        }
    }
    $after_hash = hash('sha256', $desired);
    if ($after_hash !== $wire['target_version'] || $after_hash === $before_hash) {
        throw new DomainException('block_template_candidate_changed');
    }
    $saved = wp_update_post(array('ID' => $id, 'post_content' => wp_slash($desired)), true);
    if (is_wp_error($saved) || (int) $saved !== $id) {
        throw new RuntimeException('block_template_save');
    }
    clean_post_cache($id);
    $after = artexseo_block_template_current($target['kind'], $target['block_id'], $id);
    $latest = artexseo_bridge_row($db, $wpdb->prepare("SELECT post_author,post_status,post_type,post_name FROM $wpdb->posts WHERE ID=%d", $id));
    if (!$after || $after['sha256'] !== $after_hash) {
        throw new DomainException('block_template_native_content_changed');
    }
    if ($after['native_revision_id'] <= $before['native_revision_id']) {
        throw new DomainException('block_template_native_revision_missing');
    }
    if ((int) $latest['post_author'] !== (int) $row['post_author'] || $latest['post_status'] !== $row['post_status'] ||
        $latest['post_name'] !== $row['post_name'] || $latest['post_type'] !== $row['post_type']) {
        throw new DomainException('block_template_native_identity_changed');
    }
    return array('target' => $target, 'before_version' => $before['revision'], 'after_version' => $after['revision'],
        'before_state_sha256' => $before_hash, 'after_state_sha256' => $after_hash, 'private_restore' => array('content' => $row['post_content']));
}
