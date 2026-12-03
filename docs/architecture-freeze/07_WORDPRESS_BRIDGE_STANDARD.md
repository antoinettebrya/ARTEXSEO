# 07 WordPress Bridge 标准 · WP-001

ARTEXSEO Controlled Execution Bridge 是 ARTEXSEO 管理 WordPress 对象和执行已批准操作的连接组件。每个独立 WordPress 安装登记自己的站点 ID、安装 UUID、凭据、能力档案和连接修订。单站安装通过授权后可使用相同组件。Multisite 等待专项验证。

## P3-01 历史来源

`b6ab32ab939bb2cfe9650f478cf5ef596ba2138a` 的 `wordpress_connector.go` 提供固定 HTTPS 入口、应用密码、能力探测和独立回读。 `wordpress_http.go`、`wordpress_execution.go`、`wordpress_worker.go` 与 `wordpress_readback.go` 提供审批、CAS、租约、围栏、派发、回执和对账合同。R4-01 将这些能力接入当前服务、站点成员和 PostgreSQL 账本。插件恢复 P3-01 安装 UUID、原 V1 路由、应用密码、受限字段 SQL 与事务回执。V1 Schema 按历史文件恢复。 [P3-01 指定提交](https://github.com/antoinettebrya/ARTEXSEO/commit/b6ab32ab939bb2cfe9650f478cf5ef596ba2138a)

历史 WRT-01～29 是原 P3-01 版本的验收证据。历史 WRT-30 等待外部专用站，外部写入 0 次。 [P3-01 验收](https://github.com/antoinettebrya/ARTEXSEO/blob/b6ab32ab939bb2cfe9650f478cf5ef596ba2138a/docs/seo-os-rebuild/P3_01_VALIDATION.md) · [历史外部试点](https://github.com/antoinettebrya/ARTEXSEO/blob/b6ab32ab939bb2cfe9650f478cf5ef596ba2138a/docs/seo-os-rebuild/REAL_WORDPRESS_ACCEPTANCE.md)

## R4-01 调用链

已有提案和独立 QA → `Approval@1` 个人批准 → 同站预检 → Execution Engine 认领与派发 → WordPress Connector → HTTPS Bridge V2 → 事务内比较、写入和远端回执 → 独立 REST 回读 → PostgreSQL 执行结论。

- 运营管理员在 `/function/assets` 登记、验证、轮换凭据、刷新能力或停用连接。站点成员按现有站点权限查看身份、健康、对象及修订。密钥只用于提交和已绑定的 HTTPS 客户端。
- 运营管理员使用配置的 ARTEX 认证。审批人与执行者使用已有个人 Cookie、同源校验、成员角色和会话。站点 Owner 具备执行资格，审核人必须与申请人不同。执行派发前核验批准版本、有效期、独立 QA、站点任务、连接档案和操作者权限。
- `/function/workspace` 与原审批槽位展示提案、当前审批版本和预检，可发起个人决策。 `/function/commands` 展示执行、远端修订、回执、回读、对账和撤回。22 个导航槽位沿用原路径和顺序。
- 密钥留在 ARTEX 加密存储中。连接仅使用登记的 HTTPS Origin，固定 REST 路径，拒绝重定向。连接从已核验的公网 DNS 地址中拨号，限制请求时长和响应大小。
- 能力档案来自 Bridge 对安装、事务存储和专用用户的检测，以及实际 WordPress REST 探测。无可验证样本的能力显示为不支持。编辑者改变对象版本后，预检、执行或撤回记录冲突。

## 执行协议

| 协议 | 当前用途 |
| --- | --- |
| `WordPressWrite@1`、`artexseo-bridge/1` | 保留已授权的身份和 V1 历史回执读取。V1 POST 返回 HTTP 403 |
| `WordPressWrite@2`、`artexseo-bridge/2` | 当前执行。每个动作固定任务审批、动作、站点、远端对象、版本、前后字段哈希、Payload 哈希和幂等键 |

V2 的 HMAC-SHA256 绑定执行 ID、fence、签发时间、过期时间和原始 Payload 摘要。Bridge 在相同 MySQL 事务内锁定对象、比较原字段与版本、写入允许字段、确认结果及保存回执。两次独立 HTTPS GET 用于查询回执和读取当前 WordPress 对象，存在修订时再查修订。WordPress 使用原生 REST 提供独立读回。固定 SQL 保留 P3-01 的原子 CAS，仅操作指定的本人草稿、媒体 Alt 与事务回执。

支持经验证的草稿创建、标题、正文、图片 Alt 和同站内部链接。V2 内链锁定目的对象版本，源编辑限定在批准的文字区间。条件撤回反向比较原回执与当前对象，只撤回原批准字段。已创建的草稿保留，删除和发布没有执行入口。Yoast、Rank Math、AIOSEO 以及未验证的字段没有 V2 写入能力。

派发、丢失响应或进程中断后，先按同一执行 ID 查远端账本并独立读对象。未知结果保留待对账。回执、派发和旧执行记录按原迁移保护。旧 V1 未知执行使用原协议核验。

## R4-01 配置与验收

隔离试点运行 `integrations/wordpress/test/isolated.sh`，使用 PostgreSQL 16、WordPress、MariaDB、PHP 和本地 TLS。设置 `ARTEX_WP_FIXTURE_WEB` 为静态构建路径并提供 Chromium 时，验收执行和刷新后的回执。Schema 验证检查 V1 和 V2，并校验实际生成的 V2 命令。当前验证入口是 `TestWordPressR401`、`TestWordPressConnectorBoundary`和 `TestWordPressLedgerUpgradeRetainsConnectionAndHistory`。R4-01 的 GitHub Go CI 执行了连接边界和迁移测试，隔离 WordPress 与 Chromium 由本地验收脚本完成。

WordPress 测试安装需设置 `ARTEXSEO_PILOT_USER_ID`、`ARTEXSEO_BRIDGE_SITE_ID` 和专用 32 字节 Base64 `ARTEXSEO_BRIDGE_KEY`。使用获准专用用户的 Application Password 进行登记，安装以共享时钟和 InnoDB 保证验收条件。默认配置关闭 ARTEX 派发。授权试点需同时设置 `ARTEX_SEO_WORDPRESS_WRITE_PILOT=1` 与绑定连接 ID、远端身份、能力摘要、动作和额度的 `ARTEX_SEO_WORDPRESS_PILOT_FILE`，并在 `seo.cms_write_pilot` 绑定同一连接身份。沿用原按动作计数的每日额度。

### R4-01 隔离验证

使用 WordPress 7.1.5、PHP 8.3.37、MariaDB 11.4.13 和 PostgreSQL 16.16。Chromium 在 1440px 和 412px 经真实 API 执行预检、确认、派发、回读并刷新回执。两版 Schema 校验、实际 V2 命令校验及 PHP 语法检查通过。

| 验收项 | 当前验证 |
| --- | --- |
| WRT-01～07 | HTTPS、身份和专用用户、错误凭据、非公网地址、重定向、站点和个人权限、未知字段拒绝 |
| WRT-08～11 | 在隔离 WordPress 创建草稿，重放返回原回执，负载篡改拒绝，丢失响应经对账恢复 |
| WRT-12～17 | 真实标题和修订、原 Gutenberg 字节保留、未支持描述、Alt、同站内链、远端版本冲突 |
| WRT-18～23 | 租约后撤销、超时和旧执行者拒绝、只读恢复、条件撤回、站点隔离、其他编辑者草稿拒绝 |
| WRT-24～26 | 默认关闭写入、隔离站点试点边界、桌面和移动浏览器执行 |
| WRT-27～29 | 不可改回执、P2 模拟和 P3 对象历史迁移、Bridge 与实际 REST 能力确认 |

## R4-02 安全闭环与集成 CI

V1 的 REST 兼容范围为身份和 V1 历史执行回执读取。已认证的 V1 POST 固定返回 `artexseo_legacy_write_disabled` 和 HTTP 403。测试覆盖缺失及无效站点 ID、有效站点 ID，以及旧开关缺失、为 false 和为 true 的情况。V1 身份明确返回只读能力。V2 派发及回执继续使用 V2 端点。

当前批准人来自 `approval.status=approved` 对应的精确版本。批准决策、个人回执、站点角色和成员权限版本必须匹配。执行前再次检查审批版本、申请人与批准人的身份和当前权限、任务与 QA。R4-02 使用隔离的合成 V4 样本验证版本查询。R4-03 回归按 `0020` 和 `0021` 完成撤销、独立 QA 和新子审批，并核对原决策回执。

GitHub Actions 的 `wordpress` 作业调用 `integrations/wordpress/test/isolated.sh`，使用按摘要固定的 PostgreSQL 16.16、WordPress 7.1.5 与 PHP 8.3.37、MariaDB 11.4.13、WP-CLI，以及 `go.mod` 固定的 Go。作业要求真实 HTTPS fixture、迁移回归、两版 Schema、生成的 V2 请求和两个 Chromium 尺寸。日志按命名检查项列出 PASS、FAIL 和 SKIPPED，必要用例缺失或跳过时作业失败。Chromium 执行同一隔离 WordPress 和 ARTEX API，包括批准信息、预检、确认、写入、回执刷新和真实版本冲突。

R4-02 本地以 CI 必需模式运行同一脚本，共 21 项 PASS、0 项 FAIL、0 项 SKIPPED。远端结论以对应提交的 Actions 运行记录为准。

WRT-30 保持 **BLOCKED**，待获得专用测试站和明确授权。R4-01 与 R4-02 的外部站点写入次数为 **0**。R4-03 的试点条件、最小权限、操作流程和证据格式见 [外部试点手册](R4_03_EXTERNAL_PILOT.md)。

R5-04 追加 Bridge V3 发布、回执和独立回读，以及专用账号、机器发布授权与站点策略。 [R5-04 协议与权限](R5_04_AUTONOMOUS_RELEASE.md)

R5-05 在固定的 WordPress、PHP、MariaDB 和 PostgreSQL 隔离环境通过真实草稿创建、发布、同对象正文更新、独立回读、丢失响应对账及人工编辑冲突验收。原 `wordpress` 作业同时要求 V2、V3 和双尺寸 Chromium 用例取得实际结果。写入计数来自远端事务回执及两次隔离原生 REST 编辑。WRT-30 保持 **BLOCKED**，外部写入 **0 次**。 [R5-05 验收记录](R5_05_ACCEPTANCE.md)

R6-01 通过已持久化的发送证据和原 Intent 追加重试阶段。Bridge 3.1 将内容事务与可恢复的分类、缓存和保存生命周期处理联系起来，发布验证增加独立公网正文比较。 [R6-01 调用链与验证边界](R6_01_RECOVERY_AND_RELEASE_INTEGRITY.md)

R6-01.1 的公网比较保留原摘要，并记录 `wordpress-texturize-v1`，以兼容 WordPress 默认的有限排版转换。监控重规划的每日额度等待按 UTC 重置，过期证据在原任务运行器内只读复查。 [R6-01.1 排版与额度合同](R6_01_1_RENDERING_AND_DAILY_QUOTA.md)

R6-02 增加 `WordPressBody@1`、存量静态块保留、固定目录的精确路径控制及可审计的正文模板识别。 [R6-02 正文与目录合同](R6_02_STRUCTURED_WORDPRESS_BODY.md)

## R6-04B 页面目录与受管对象更新

`WordPressInventory@1` 通过签名的只读 `GET /wp-json/artexseo/v3/inventory` 枚举站点内已发布且无密码保护的标准 `post` 和 `page`。分页使用递增对象 ID、扫描 ID 上界和修改时间上界。下一次增量扫描从上一轮时间边界开始。完整扫描仍需要独立核实缺失对象，避免将并发编辑或链接调整误判为删除。返回对象类型、实际固定链接、修改时间、当前作者、版本和能力状态。页面构建器、不能验证的固定链接和不兼容的正文保留在资产目录，并标明原因。

在专用 Bridge 账户授予 `artexseo_inventory_pages` 能力后，可启用只读目录。受管写入另需 `artexseo_update_managed_objects`、发布总开关，以及站点和 Bridge 各自授权的对象类型、目录和字段。以下示例将页面 `/services/` 下的标准子页面限定为标题及正文更新。既有 `ARTEXSEO_BRIDGE_RELEASE_PATHS` 精确路径和创建目录规则沿用原合同。

```php
define('ARTEXSEO_BRIDGE_INVENTORY_ENABLED', true);
define('ARTEXSEO_BRIDGE_RELEASE_ENABLED', true);
define('ARTEXSEO_BRIDGE_MANAGED_UPDATE_RULES', [
    ['object_type' => 'page', 'prefix' => '/services/', 'fields' => ['title', 'content']],
]);
```

静态首页可通过独立规则 `['object_type' => 'page', 'prefix' => '/', 'fields' => ['content'], 'static_home' => true]` 授权。此规则只覆盖首页。Bridge 在写入事务中核对并锁定 WordPress 的首页分配，要求当前启用静态首页，且准入对象与 `page_on_front` 对应。恢复和读回继续验证同一对象、路径和原回执。博客文章索引及其模板没有首页内容写入权限。

`WordPressPublish@3` 授权绑定安装身份、能力指纹、页面准入、对象类型和 ID、准确路径、版本、允许动作和字段摘要。`WordPressBody@3` 绑定冻结原始正文的 SHA-256。正文合同允许更新兼容的段落、标题、同站链接、强调、固定结构的列表以及已有正文图片的 Alt 和图注。受保护块、图片地址、附件引用和其余固定内容按原字节保留。特色图片、发布状态、作者、路径和对象身份进入校验边界。写入提交后使用带类型的 Bridge 对象读回、WordPress 原生 REST 和独立公开页面比较。条件恢复沿用原操作和回执证据，按现有 `ARTEXSEO_BRIDGE_RELEASE_RESTORE` 开关重新授权。

隔离 `TestWordPressR604ManagedBridge` 覆盖分批完整扫描、增量扫描、两轮 `post` 更新、两轮 `page` 更新和一次 `page` 条件恢复。两类对象均由另一账号创建。测试核对原作者、真实附件、特色图、版本、正文及公开页面，并验证未知响应后可读取原回执。受限标题修改、替换图片地址与过期正文哈希被拒绝。该专项使用隔离 WordPress 7.1.5、PHP 8.3.37、MariaDB 11.4.13 和 HTTPS，执行五次受管写入，外部写入为零。WRT-30 继续沿用外部试点授权条件。

独立的 `TestWordPressR604ManagedWorkflow` 使用原 Scheduler、共享 Worker 和 PostgreSQL 验证标准页面、嵌套页面及静态首页。嵌套页面完成两次独立准入和更新，第三轮独立审核确认无需修改，共发送两次写入。标准页面和静态首页各验证一次写入。每个对象首个写入响应丢失后仍使用原操作回读，写入次数未增加。首页切换为博客列表后，旧静态首页身份失效。测试中的模型响应来自本地夹具。
