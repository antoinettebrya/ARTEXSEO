<?php

defined('ABSPATH') || exit;

function artexseo_bridge_register_admin(string $plugin_file): void {
    add_action('admin_post_artexseo_bridge_issue_connection_code', 'artexseo_bridge_admin_issue_code');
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

function artexseo_bridge_admin_issue_code(): void {
    if (!current_user_can('manage_options') || !is_ssl() || ($_SERVER['REQUEST_METHOD'] ?? '') !== 'POST') {
        wp_die('请使用 HTTPS 并以管理员身份生成连接码。', '', array('response' => 403));
        return;
    }
    check_admin_referer('artexseo_bridge_issue_connection_code');
    $generation = filter_var($_POST['expected_generation'] ?? '0', FILTER_VALIDATE_INT, array('options' => array('min_range' => 0)));
    if ($generation === false) {
        wp_die('请求无效，请刷新设置页。', '', array('response' => 400));
        return;
    }
    $code = artexseo_bridge_issue_connection_code($generation);
    if (is_wp_error($code)) {
        $message = match ($code->get_error_code()) {
            'artexseo_pairing_already_bound' => '本站已经配对。现有连接凭据不会重新显示。',
            'artexseo_pairing_generation' => '连接码已更新。请返回设置页，核对状态后再重新生成。',
            default => '暂时无法生成连接码。请检查 WordPress 和站点地址是否使用同一个 HTTPS 地址，以及专用执行账号和应用密码功能是否可用。',
        };
        wp_die(esc_html($message), '', array('response' => $code->get_error_data()['status']));
        return;
    }
    nocache_headers();
    header('Cache-Control: no-store, private, max-age=0');
    header('Referrer-Policy: no-referrer');
    header("Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'");
    $url = admin_url('options-general.php?page=artexseo-bridge');
    $message = '<p>请复制连接码并在 ARTEXSEO 中粘贴。连接码只在本次显示，须在 15 分钟内完成配对。请勿分享。</p>' .
        '<label for="artexseo-connection-code">连接码</label><br><textarea id="artexseo-connection-code" rows="6" cols="72" readonly>' .
        esc_html($code) . '</textarea><p><a href="' . esc_url($url) . '">返回 ARTEXSEO Bridge 设置</a></p>';
    wp_die($message, 'ARTEXSEO Bridge 连接码', array('response' => 200));
}

function artexseo_bridge_admin_page(string $plugin_file): void {
    if (!current_user_can('manage_options')) {
        wp_die('你没有权限查看 ARTEXSEO Bridge 设置。', '', array('response' => 403));
        return;
    }

    $version = get_file_data($plugin_file, array('version' => 'Version'))['version'];
    $identity = get_option('artexseo_bridge_identity', '');
    $manual = artexseo_bridge_manual_config();
    $site = artexseo_bridge_scope();
    $pairing = $manual ? array() : artexseo_bridge_pairing_state();
    $user = artexseo_bridge_user_id();
    $valid_user = $user > 0 && get_user_by('id', $user) !== false;
    $valid_key = artexseo_bridge_secret() !== '';
    $states = array(
        'ARTEXSEO 站点 ID' => $manual ? artexseo_bridge_admin_config_state('ARTEXSEO_BRIDGE_SITE_ID', $site !== '')
            : ($site === '' ? '待配对' : '已配对'),
        '当前后台连接' => is_ssl() ? 'HTTPS' : 'WordPress 未识别为 HTTPS',
        'WordPress 专用用户 ID' => $manual ? artexseo_bridge_admin_config_state('ARTEXSEO_PILOT_USER_ID', $valid_user)
            : ($valid_user ? '账号已找到' : '待初始化'),
        'Bridge 签名密钥' => $manual ? artexseo_bridge_admin_config_state('ARTEXSEO_BRIDGE_KEY', $valid_key)
            : ($valid_key ? '已生成' : '待初始化'),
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
        <?php if (!$manual) : ?>
            <h2>自动接入</h2>
            <?php if ($site !== '') : ?>
                <p>本站已与 ARTEXSEO 配对。</p>
            <?php elseif (is_ssl() && artexseo_bridge_pairing_origin() !== '') : ?>
                <p>生成连接码，再粘贴到 ARTEXSEO 的 WordPress Bridge 设置。重新生成会使此前未配对的连接码失效。</p>
                <form method="post" action="<?php echo esc_url(admin_url('admin-post.php')); ?>">
                    <input type="hidden" name="action" value="artexseo_bridge_issue_connection_code">
                    <input type="hidden" name="expected_generation" value="<?php echo esc_attr((string) ($pairing['generation'] ?? 0)); ?>">
                    <?php wp_nonce_field('artexseo_bridge_issue_connection_code'); ?>
                    <?php submit_button(!empty($pairing['password_uuid']) ? '重新生成连接码' : '生成连接码'); ?>
                </form>
            <?php else : ?>
                <p>请使用 HTTPS 访问后台，并确认 WordPress 地址与站点地址使用相同的根 HTTPS 地址。</p>
            <?php endif; ?>
        <?php else : ?>
            <p>当前站点沿用原有私有配置。</p>
            <details>
                <summary>查看旧版接入说明</summary>
                <ol>
                    <li>在 ARTEXSEO 登记本站的 HTTPS 地址，复制平台显示的站点 ID。</li>
                    <li>在 WordPress「用户」中配置专用执行账号，为其单独创建应用密码。基本连接只需 <code>read</code> 和 <code>edit_posts</code>。请勿授予删除、发布、编辑他人内容或管理员权限。</li>
                    <li>替换下方示例的占位值，在 <code>wp-config.php</code> 或已有的私有部署配置中设置这些常量。配置须在加载 <code>wp-settings.php</code> 之前生效。</li>
                    <li>回到 ARTEXSEO，在 WordPress Bridge 连接表单填写上方的「WordPress 安装 UUID」作为站点标识，再填写专用用户名、应用密码和与本站相同的签名密钥，验证连接。</li>
                </ol>
                <pre><code><?php echo esc_html($example); ?></code></pre>
                <p>应用密码和签名密钥应保存在私有配置或密钥管理工具中。</p>
            </details>
        <?php endif; ?>
    </div>
    <?php
}

function artexseo_bridge_admin_config_state(string $constant, bool $valid): string {
    return defined($constant) ? ($valid ? '已配置' : '配置无效') : '未配置';
}
