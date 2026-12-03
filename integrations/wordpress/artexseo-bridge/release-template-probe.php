<?php

defined('ABSPATH') || exit;

// Resolve and render only the ordinary, anonymous front-end request that the
// proof names. The observer never accepts a PHP filename, template ID or body.
function artexseo_template_probe_claim(): array {
    $header = $_SERVER['HTTP_X_ARTEXSEO_TEMPLATE_PROBE'] ?? '';
    $nonce = $_GET['_artexseo_template_probe'] ?? '';
    if ($header === '' || !artexseo_bridge_uuid($nonce) || ($_SERVER['REQUEST_METHOD'] ?? '') !== 'GET' ||
        !is_ssl() || is_user_logged_in() || count($_GET) !== 1 || preg_match('/^([0-9]{13}):([0-9a-f]{64}):([0-9a-f]{64})$/D', $header, $claim) !== 1) {
        return array();
    }
    list(, $expires, $revision, $proof) = $claim;
    $now = (int) floor(microtime(true) * 1000);
    if ((int) $expires <= $now || (int) $expires > $now + 12000) {
        return array();
    }
    $request = wp_parse_url($_SERVER['REQUEST_URI'] ?? '');
    $path = is_array($request) ? rawurldecode($request['path'] ?? '') : '';
    $secret = artexseo_bridge_secret();
    $site = artexseo_bridge_scope();
    $remote = get_option('artexseo_bridge_identity');
    $origin = rtrim(home_url(), '/');
    if (!artexseo_template_safe_path($path) || ($request['query'] ?? '') !== '_artexseo_template_probe=' . $nonce ||
        $site === '' || $secret === '' || !artexseo_bridge_uuid($remote) || !preg_match('#^https://[a-z0-9.-]+$#D', $origin) ||
        $origin !== rtrim(site_url(), '/') || $revision !== artexseo_template_discovery_capability()) {
        return array();
    }
    $signed = array(ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT, 'request', $nonce, $expires, $site, $remote, $origin, $revision, $path);
    if (!hash_equals(hash_hmac('sha256', implode("\n", $signed), $secret), $proof)) {
        return array();
    }
    return compact('nonce', 'revision', 'site', 'remote', 'origin', 'path');
}

final class Artexseo_Template_Observation {
    private array $sources = array();
    private array $included = array();
    private string $assetMarkup = '';
    private array $styleFiles = array();
    private array $elementorLibraries = array();
    private string $elementorMarkupTail = '';
    private array $details;
    private bool $finished = false;
    private bool $incomplete = false;

    public function __construct(private array $claim, string $template) {
        $theme = wp_get_theme();
        $parent = $theme->parent();
        $subject = get_queried_object();
        $this->details = array('contract_version' => ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT, 'path' => $claim['path'],
            'url' => $claim['origin'] . wp_parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH), 'context' => artexseo_template_context(),
            'theme' => $theme->get_stylesheet(), 'theme_version' => $theme->get('Version'),
            'parent_theme' => $theme->get_template(), 'parent_version' => $parent ? $parent->get('Version') : '',
            'source' => artexseo_template_main_source($template), 'observed_at' => gmdate('Y-m-d\TH:i:s\Z'));
        if ($subject instanceof WP_Post && $subject->post_status === 'publish' && $subject->post_password === '') {
            $this->details['object_type'] = $subject->post_type;
            $this->details['object_id'] = (int) $subject->ID;
            $builder = artexseo_template_builder((int) $subject->ID);
            if ($builder !== null) {
                $this->details['builder'] = $builder;
            }
        } elseif ($subject instanceof WP_Term) {
            $this->details['object_type'] = 'term:' . $subject->taxonomy;
            $this->details['object_id'] = (int) $subject->term_id;
        } elseif ($subject instanceof WP_Post_Type) {
            $this->details['object_type'] = 'post_type:' . $subject->name;
        }
        // Theme bootstrap helpers, such as the active functions.php, are
        // real dependencies. WordPress and plugin paths fail the theme scope.
        $this->included = get_included_files();
        foreach ($this->included as $file) {
            $this->classicPart($file);
        }
    }

    private function record(array $source): void {
        if (!$source || count($this->sources) >= 64 && !isset($this->sources[$source['id']])) {
            $this->incomplete = true;
            return;
        }
        if (($this->details['source']['id'] ?? '') !== $source['id']) {
            $this->sources[$source['id']] = $source;
        }
    }

    private function partRole(string $part, array $attributes, int $post = 0): string {
        $terms = $post > 0 ? wp_get_object_terms($post, 'wp_template_part_area', array('fields' => 'slugs')) : array();
        $area = !is_wp_error($terms) && $terms ? $terms[0] : ($attributes['area'] ?? '');
        if (in_array($area, array('header','footer','navigation'), true)) {
            return $area;
        }
        $slug = substr($part, (int) strrpos($part, '/') + 1);
        return preg_match('/^(header|footer|navigation)(?:-|$)/', $slug, $match) === 1 ? $match[1] : 'part';
    }

    public function blockPartPost(string $id, array $attributes, WP_Post $post, string $content): void {
        $role = $this->partRole($id, $attributes, (int) $post->ID);
        $this->record(artexseo_template_effective(artexseo_template_post_source((int) $post->ID, 'wp_template_part', $role, $id,
            get_stylesheet()), $content));
    }

    public function blockPartFile(string $id, array $attributes, string $file, string $content): void {
        $this->record(artexseo_template_effective(artexseo_template_file_source($file, 'wp_template_part', $this->partRole($id, $attributes), $id), $content));
    }

    public function missingPart(): void {
        $this->incomplete = true;
    }

    public function navigation(string $content, array $block): string {
        $id = $block['attrs']['ref'] ?? null;
        if (is_int($id) && $id > 0) {
            $this->record(artexseo_template_post_source($id, 'wp_navigation', 'navigation', 'wp_navigation:' . $id));
        } elseif (!empty($block['innerBlocks'])) {
            $raw = serialize_blocks($block['innerBlocks']);
            $hash = hash('sha256', $raw);
            $this->record(artexseo_template_source('inline-navigation:' . $hash, 'inline_navigation', 'navigation', 'runtime', $hash));
        } else {
            // Core can construct fallback navigation dynamically. Do not run
            // its create/default routine again to infer a database dependency.
            $this->incomplete = true;
        }
        return $content;
    }

    public function classicPart(string $file): void {
        $part = artexseo_template_file_source($file, 'classic_php', '');
        if ($part) {
            $this->record($part);
        }
    }

    public function classicMenu(array $items, object $args): array {
        $menu = wp_get_nav_menu_object($args->menu ?? '');
        if (!$menu instanceof WP_Term || count($items) > 256) {
            $this->incomplete = true;
            return $items;
        }
        $shape = array_map(static fn(object $item): array => array((int) $item->ID, (int) $item->menu_item_parent,
            (string) $item->title, (string) $item->url, (string) $item->type, (int) $item->object_id), $items);
        $this->record(artexseo_template_source('nav_menu:' . $menu->term_id, 'classic_menu', 'navigation', 'database',
            hash('sha256', wp_json_encode($shape)), array('term_id' => $menu->term_id)));
        return $items;
    }

    public function elementorLibrary(mixed $document, mixed $excerpt): void {
        if ($excerpt || !$document instanceof \Elementor\Core\Base\Document) {
            return;
        }
        $post = $document->get_post();
        if (!$post instanceof WP_Post || $post->post_type !== 'elementor_library' ||
            $post->post_status !== 'publish' || $post->post_password !== '') {
            return;
        }
        $id = (int) $post->ID;
        if (isset($this->elementorLibraries[$id]) || isset($this->sources['elementor_library:' . $id])) {
            return;
        }
        $builder = artexseo_template_builder($id);
        if (count($this->elementorLibraries) >= 64 || ($builder['status'] ?? '') !== 'discovered') {
            $this->incomplete = true;
            return;
        }
        $last = wp_get_latest_revision_id_and_total_count($id);
        $this->elementorLibraries[$id] = artexseo_template_source('elementor_library:' . $id, 'elementor_library',
            'builder_dependency', 'database', $builder['sha256'], array(
                'post_id' => $id, 'modified_gmt' => $post->post_modified_gmt,
                'native_revision_id' => is_array($last) ? (int) $last['latest_id'] : 0,
            ));
    }

    private function observeElementorMarkup(string $html): void {
        if (!$this->elementorLibraries) {
            return;
        }
        $chunk = $this->elementorMarkupTail . $html;
        foreach ($this->elementorLibraries as $id => $source) {
            // The native renderer may be called by a theme that discards its
            // output. Require the native document wrapper in the real response.
            if (str_contains($chunk, 'data-elementor-id="' . $id . '"')) {
                $this->record($source);
                unset($this->elementorLibraries[$id]);
            }
        }
        $this->elementorMarkupTail = substr($chunk, -64);
    }

    private function observeStylesheet(string $url, int $depth = 0, string $parent = ''): void {
        if ($depth > 4 || count($this->styleFiles) >= 32 || strlen($url) > 768 || strpbrk($url, "\\<>") !== false) {
            return;
        }
        if ($parent !== '' && !preg_match('#^(?:[a-z][a-z0-9+.-]*:|/)#i', $url)) {
            $url = substr($parent, 0, (int) strrpos($parent, '/') + 1) . $url;
        }
        if (str_starts_with($url, '//')) {
            $url = 'https:' . $url;
        } elseif (str_starts_with($url, '/')) {
            $url = $this->claim['origin'] . $url;
        }
        $parts = wp_parse_url($url);
        if (!is_array($parts) || ($parts['scheme'] ?? '') !== 'https' ||
            'https://' . ($parts['host'] ?? '') !== $this->claim['origin'] ||
            isset($parts['user']) || isset($parts['pass']) || isset($parts['port']) || isset($parts['fragment']) || !isset($parts['path'])) {
            return;
        }
        $path = $parts['path'];
        foreach (array(array(get_stylesheet_directory_uri(), get_stylesheet_directory()),
            array(get_template_directory_uri(), get_template_directory())) as list($uri, $directory)) {
            $base = rtrim((string) wp_parse_url($uri, PHP_URL_PATH), '/') . '/';
            if ($base === '/' || !str_starts_with($path, $base)) {
                continue;
            }
            $relative = substr($path, strlen($base));
            if (preg_match('#^(?:[a-zA-Z0-9_-][a-zA-Z0-9_.-]*/)*[a-zA-Z0-9_-][a-zA-Z0-9_.-]*\.css$#D', $relative) !== 1 ||
                isset($this->styleFiles[$path])) {
                return;
            }
            $file = realpath($directory . '/' . $relative);
            if ($file === false || artexseo_template_path_under($file, $directory) !== $relative) {
                return;
            }
            $this->styleFiles[$path] = true;
            $source = artexseo_template_file_source($file, 'classic_css', 'stylesheet');
            if (!$source) {
                $this->incomplete = true;
                return;
            }
            $this->record($source);
            // Support ordinary local, relative CSS imports. Other formats
            // stay outside the editable discovery scope.
            $css = file_get_contents($file, false, null, 0, 1024 * 1024);
            if (is_string($css)) {
                $clean = preg_replace('#/\*.*?\*/#s', '', $css);
                if (is_string($clean) && preg_match_all('~@import\s+(?:url\(\s*)?([\x22\x27]?)([a-zA-Z0-9_./-]+\.css)\1~i', $clean, $imports)) {
                    foreach (array_slice($imports[2], 0, 32) as $import) {
                        $this->observeStylesheet($import, $depth + 1, $this->claim['origin'] . $path);
                    }
                }
            }
            return;
        }
    }

    private function observeStylesheets(): void {
        $tags = new WP_HTML_Tag_Processor($this->assetMarkup);
        while ($tags->next_tag('LINK')) {
            $relationship = $tags->get_attribute('rel');
            $href = $tags->get_attribute('href');
            if (is_string($relationship) && is_string($href) &&
                preg_match('/(?:^|\s)stylesheet(?:$|\s)/i', $relationship) === 1) {
                $this->observeStylesheet($href);
            }
        }
    }

    public function finish(): void {
        foreach (array_diff(get_included_files(), $this->included) as $file) {
            $this->classicPart($file);
        }
        $last = error_get_last();
        $this->finished = $last === null || !in_array($last['type'], array(E_ERROR,E_PARSE,E_CORE_ERROR,E_COMPILE_ERROR,E_USER_ERROR), true);
    }

    public function buffer(string $html, int $phase): string {
        $this->observeElementorMarkup($html);
        if (strlen($this->assetMarkup) < 256 * 1024) {
            $this->assetMarkup .= substr($html, 0, 256 * 1024 - strlen($this->assetMarkup));
        }
        if (!($phase & PHP_OUTPUT_HANDLER_FINAL)) {
            return '';
        }
        $this->observeStylesheets();
        $details = $this->details;
        if (!$details['source']) {
            $details['status'] = 'unsupported';
            $details['reason'] = 'active_template_source_outside_adapters';
            $details['source'] = (object) array();
        } elseif (!$this->finished || $this->incomplete) {
            $details['status'] = 'partial';
            $details['reason'] = $this->finished ? 'template_dependency_unresolved' : 'template_render_incomplete';
        } else {
            $details['status'] = 'resolved';
        }
        ksort($this->sources);
        $details['parts'] = array_values($this->sources);
        $details['digest'] = hash('sha256', wp_json_encode(array_diff_key($details, array('observed_at' => true))));
        $payload = wp_json_encode($details, JSON_INVALID_UTF8_SUBSTITUTE);
        $c = $this->claim;
        $proof = hash_hmac('sha256', implode("\n", array(ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT, 'response', $c['nonce'],
            $c['site'], $c['remote'], $c['origin'], $c['revision'], hash('sha256', $payload))), artexseo_bridge_secret());
        return wp_json_encode(array('payload' => $payload, 'proof' => $proof));
    }
}

add_action('template_redirect', static function (): void {
    $probe = artexseo_template_probe_claim();
    if (!$probe) {
        return;
    }
    if (!defined('DONOTCACHEPAGE')) {
        define('DONOTCACHEPAGE', true);
    }
    add_action('wp_before_include_template', static function (string $file) use ($probe): void {
        if (headers_sent()) {
            return;
        }
        $observer = new Artexseo_Template_Observation($probe, $file);
        nocache_headers();
        header('Content-Type: application/json; charset=UTF-8');
        header('X-ArtexSEO-Template-Proof: ' . ARTEXSEO_TEMPLATE_DISCOVERY_CONTRACT);
        header('X-Content-Type-Options: nosniff');
        add_action('render_block_core_template_part_post', array($observer, 'blockPartPost'), 10, 4);
        add_action('render_block_core_template_part_file', array($observer, 'blockPartFile'), 10, 4);
        add_action('render_block_core_template_part_none', array($observer, 'missingPart'));
        add_filter('render_block_core/navigation', array($observer, 'navigation'), PHP_INT_MAX, 2);
        add_filter('wp_nav_menu_objects', array($observer, 'classicMenu'), PHP_INT_MAX, 2);
        add_action('wp_before_load_template', array($observer, 'classicPart'));
        add_action('elementor/frontend/get_builder_content', array($observer, 'elementorLibrary'), 10, 2);
        add_action('shutdown', array($observer, 'finish'), 0);
        ob_start(array($observer, 'buffer'), 65536);
    }, PHP_INT_MIN);
}, PHP_INT_MIN);
