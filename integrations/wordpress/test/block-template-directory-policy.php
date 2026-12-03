<?php

if (wp_get_environment_type() !== 'local' || !defined('WP_CLI') || !WP_CLI) {
    exit;
}

$case = $args[0] ?? '';
$owner = (int) ($args[1] ?? 0);
$scope = match ($case) {
    'directory', 'disabled', 'malformed_targets' => array('theme' => 'artex-runtime-block', 'kinds' => array('wp_template_part', 'wp_template'), 'create_override' => true),
    'reordered' => array('theme' => 'artex-runtime-block', 'kinds' => array('wp_template', 'wp_template_part'), 'create_override' => true),
    'parts' => array('theme' => 'artex-runtime-block', 'kinds' => array('wp_template_part'), 'create_override' => false),
    'wrong_theme' => array('theme' => 'unrelated-theme', 'kinds' => array('wp_template'), 'create_override' => true),
    'invalid' => array('theme' => 'artex-runtime-block', 'kinds' => array('wp_template','wp_template'), 'create_override' => true),
    'legacy' => null,
    default => WP_CLI::error('Unknown isolated directory-policy case'),
};
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DEPLOY_ENABLED', $case !== 'disabled');
if ($scope !== null) {
    define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DIRECTORY', $scope);
}
$exact = array('kind' => 'wp_template', 'block_id' => 'artex-runtime-block//front-page', 'create_override' => false);
$duplicate = array('kind' => 'wp_template', 'block_id' => 'artex-runtime-block//ambiguous', 'create_override' => true);
$targets = $case === 'malformed_targets' ? array($exact, array('block_id' => $duplicate['block_id'])) : array($exact, $duplicate, $duplicate);
define('ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_TARGETS', $targets);

// Duplicate exact targets must deny that object even with directory scope.
wp_set_current_user($owner);
if (artexseo_block_template_rule('wp_template', $duplicate['block_id']) !== array()) {
    WP_CLI::error('Ambiguous exact target expanded through directory policy');
}
if (in_array($case, array('disabled', 'malformed_targets'), true)) {
    if (artexseo_block_template_deployment_enabled() || artexseo_block_template_rule('wp_template_part', 'artex-runtime-block//header')) {
        WP_CLI::error('Disabled Block deployment granted access');
    }
    echo 'disabled';
    return;
}
if (artexseo_block_template_rule('wp_template', $exact['block_id']) !== $exact) {
    WP_CLI::error('Directory policy overrode an exact file-override restriction');
}

$prefix = 'artex-runtime-block//';
$post = artexseo_block_template_rule('wp_template', $prefix . 'index');
$part = artexseo_block_template_rule('wp_template_part', $prefix . 'header');
$expected_post = in_array($case, array('directory','reordered'), true);
$expected_part = $expected_post || $case === 'parts';
if ((bool) $post !== $expected_post || (bool) $part !== $expected_part ||
    ($post['create_override'] ?? false) !== $expected_post ||
    ($part['create_override'] ?? false) !== $expected_post ||
    artexseo_block_template_rule('wp_template', 'unrelated-theme//index') ||
    artexseo_block_template_rule('wp_navigation', $prefix . 'header') ||
    artexseo_block_template_rule('wp_template', $prefix . '../index')) {
    WP_CLI::error('Block directory authorization escaped the active theme, kinds or file-override scope');
}

$identity = artexseo_release_identity_record();
$version = $identity['template_deployment_capability_version'] ?? '';
if (!in_array('block_theme', $identity['template_deployment_adapters'] ?? array(), true) || !artexseo_bridge_hash($version) ||
    (!$expected_part && artexseo_block_template_deployment_proof() !== hash('sha256', wp_json_encode($targets)))) {
    WP_CLI::error('Block deployment capability fingerprint was missing or broke legacy compatibility');
}

$without_permission = get_user_by('login', 'fixture-pilot');
if (!$without_permission) {
    WP_CLI::error('Fixture account without deployment permission is missing');
}
wp_set_current_user($without_permission->ID);
if (artexseo_block_template_deployment_enabled() || artexseo_block_template_rule('wp_template_part', $prefix . 'header')) {
    WP_CLI::error('Directory policy bypassed artexseo_deploy_block_templates permission');
}
echo $version;
