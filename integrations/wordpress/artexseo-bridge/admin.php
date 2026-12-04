<?php

defined('ABSPATH') || exit;

function artexseo_bridge_register_admin(string $plugin_file): void {
    add_action('admin_menu', static function () use ($plugin_file): void {
        add_options_page('ARTEXSEO Bridge', 'ARTEXSEO Bridge', 'manage_options', 'artexseo-bridge',
            static function () use ($plugin_file): void {
                artexseo_bridge_admin_page($plugin_file);
            });
    });

    add_filter('plugin_action_links_' . plugin_basename($plugin_file), static function (array $links): array {
        if (current_user_can('manage_options')) {
            $url = admin_url('options-general.php?page=artexseo-bridge');
            array_unshift($links, '<a href="' . esc_url($url) . '">设置</a>');
        }
        return $links;
    });
}

function artexseo_bridge_admin_page(string $plugin_file): void {
    if (!current_user_can('manage_options')) {
        wp_die('你没有权限查看 ARTEXSEO Bridge 设置。', '', array('response' => 403));
        return;
    }

    $version = get_file_data($plugin_file, array('version' => 'Version'))['version'];
    $identity = get_option('artexseo_bridge_identity', '');
    $user = defined('ARTEXSEO_PILOT_USER_ID') ? ARTEXSEO_PILOT_USER_ID : null;
    $valid_user = (is_int($user) || is_string($user)) &&
        filter_var($user, FILTER_VALIDATE_INT, array('options' => array('min_range' => 1))) !== false &&
        get_user_by('id', (int) $user) !== false;
    $valid_key = defined('ARTEXSEO_BRIDGE_KEY') && is_string(ARTEXSEO_BRIDGE_KEY) && artexseo_bridge_secret() !== '';
    $states = array(
        'ARTEXSEO 站点 ID' => artexseo_bridge_admin_config_state('ARTEXSEO_BRIDGE_SITE_ID', artexseo_bridge_scope() !== ''),
        '当前后台连接' => is_ssl() ? 'HTTPS' : 'WordPress 未识别为 HTTPS',
        'WordPress 专用用户 ID' => artexseo_bridge_admin_config_state('ARTEXSEO_PILOT_USER_ID', $valid_user),
        'Bridge 签名密钥' => artexseo_bridge_admin_config_state('ARTEXSEO_BRIDGE_KEY', $valid_key),
    );
    $example = <<<'PHP'
define('ARTEXSEO_BRIDGE_SITE_ID', '<ARTEXSEO 站点 ID>');
define('ARTEXSEO_PILOT_USER_ID', 0); // 替换为专用用户的数字 ID
define('ARTEXSEO_BRIDGE_KEY', '<32 字节随机密钥的 Base64 值>');
PHP;
    ?>
    <div class="wrap">
        <h1>ARTEXSEO Bridge</h1>
        <p>此页显示本站接入信息。连接成功与否以 ARTEXSEO 中的验证结果为准。</p>
        <table class="widefat striped">
            <tbody>
                <tr><th scope="row">插件版本</th><td><?php echo esc_html($version); ?></td></tr>
                <tr><th scope="row">WordPress 安装 UUID</th><td>
                    <?php if (artexseo_bridge_uuid($identity)) : ?>
                        <code><?php echo esc_html($identity); ?></code>
                    <?php else : ?>
                        未生成或无效
                    <?php endif; ?>
                </td></tr>
                <?php foreach ($states as $label => $value) : ?>
                    <tr><th scope="row"><?php echo esc_html($label); ?></th><td><?php echo esc_html($value); ?></td></tr>
                <?php endforeach; ?>
            </tbody>
        </table>
        <h2>接入步骤</h2>
        <ol>
            <li>在 ARTEXSEO 登记本站的 HTTPS 地址，复制平台显示的站点 ID。</li>
            <li>在 WordPress「用户」中配置专用执行账号，为其单独创建应用密码。基本连接只需 <code>read</code> 和 <code>edit_posts</code>。请勿授予删除、发布、编辑他人内容或管理员权限。</li>
            <li>替换下方示例的占位值，在 <code>wp-config.php</code> 或已有的私有部署配置中设置这些常量。配置须在加载 <code>wp-settings.php</code> 之前生效。</li>
            <li>回到 ARTEXSEO，在 WordPress Bridge 连接表单填写上方的「WordPress 安装 UUID」作为站点标识，再填写专用用户名、应用密码和与本站相同的签名密钥，验证连接。</li>
        </ol>
        <pre><code><?php echo esc_html($example); ?></code></pre>
        <p>应用密码和签名密钥应保存在私有配置或密钥管理工具中。</p>
    </div>
    <?php
}

function artexseo_bridge_admin_config_state(string $constant, bool $valid): string {
    return defined($constant) ? ($valid ? '已配置' : '配置无效') : '未配置';
}
