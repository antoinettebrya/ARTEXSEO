# R4-03 WordPress 外部专用站试点 · WRT-30

**当前结论　WRT-30 = BLOCKED。** 尚无外部专用站、连接凭据或明确写入授权。站点身份、能力、草稿、修订、回读、撤回和冲突证据均待实测，外部实际写入 **0 次**。

R4-02 基线为 `8f4f1b4a3ced78776c697c39f3f2e04292c8c3b6`。对应 GitHub Actions 的七个作业通过，其中 `wordpress` 在隔离 WordPress 验收中报告 21 项通过、0 项失败、0 项跳过。R4-03 增加真实 PostgreSQL 父子审批回归。WRT-30 的证据必须来自本手册所列的获准外部站、实际数据和本次部署。 [R4-02 CI](https://github.com/antoinettebrya/ARTEXSEO/actions/runs/46793313654) · [Bridge 标准](07_WORDPRESS_BRIDGE_STANDARD.md)

## 开始条件

1. 取得明确授权并记录专用 HTTPS Origin、ARTEXSEO `site_id`、操作人、批准人、窗口和允许的草稿操作。将安装配置、草稿创建和修改、条件撤回、人工编辑列入相应授权。内容清理单独确认。没有专用站和明确写入授权时停在准备阶段。
2. 确认站点是独立 HTTPS 域名、单站 WordPress 和独立测试数据库，`wp_posts` 与 Bridge 执行回执表使用 InnoDB。启用文章修订。使用全新的测试内容、专用 WP 用户和 Bridge 安装 UUID，排除生产内容、生产账号及生产数据库。
3. 通过正常 NTP 同步 ARTEXSEO、其 PostgreSQL 和 WordPress 主机，记录 UTC 时间与偏差。V2 验证签发、过期时间，签发时间最多可领先 WordPress 2 秒。
4. 确认可在实际部署中由申请人走现有业务入口创建 SEO 任务、提案、独立 QA 和 `Approval@1`。当前分支的 Bridge 支持读取已有审批、个人决策、预检、执行和回读，尚无创建或重新申请审批的产品入口。隔离测试通过启用生产约束的 PostgreSQL 准备合法的待审记录，在真实 HTTP 路由完成决策和执行。若试点部署无法通过获准的业务入口生成审批，继续保持 BLOCKED，勿在试点库运行隔离 fixture 或手工填入审批。
5. 备份专用站数据库和 Bridge 配置，预存可恢复的路径。确认站点 Owner、申请人和独立审批者的站点角色，申请人和审批者必须是不同的个人账号。准备一个未开启写入的 ARTEXSEO 试点实例。若实例已有其他站点的 `seo.cms_write_pilot` 绑定，使用专用实例或数据库，保留既有锚点和历史。

## A · 安装、身份和连接

1. 在获准的专用站安装并启用本次受测提交的 Bridge。将 `home_url()` 和 `site_url()` 配置为同一根 HTTPS Origin。核对证书信任链、主机名、有效期和从 ARTEXSEO 侧解析的公网 A/AAAA，确认 REST 固定入口可以直接访问、不重定向。
2. 创建独立 WP 角色和单独的执行账号。角色仅授予 `read` 与 `edit_posts`，用专用站管理员核对角色与用户实际权限。该账号不能发布、删除、编辑他人内容或已发布文章，不能管理 WordPress、插件、主题和用户。经准备操作授权后，为它预置一篇有原始标题、原始正文和修订的本人测试草稿，供能力发现验证编辑上下文。记录为准备操作，B 阶段另外由 Bridge 创建验收草稿。 [WordPress 角色与权限](https://developer.wordpress.org/plugins/users/roles-and-capabilities/) · [WP-CLI 权限检查](https://developer.wordpress.org/cli/commands/cap/)
3. 为专用用户创建单独的 Application Password，在受控密钥存储中生成 32 字节随机 HMAC Key，以标准 Base64 形式注入授权环境。WordPress 私有配置设置 `ARTEXSEO_PILOT_USER_ID`、`ARTEXSEO_BRIDGE_SITE_ID`、`ARTEXSEO_BRIDGE_KEY`。从插件安装记录读取生成的 `artexseo_bridge_identity`，核对它属于此站。 [WordPress 应用密码](https://developer.wordpress.org/advanced-administration/security/application-passwords/)
4. 在 ARTEXSEO 先登记同一专用站及授权路径。使用 `/function/assets` 的连接管理登记登录名、Application Password、Bridge Key 和预期安装 UUID，首次登记的 `expected_revision` 为 0。执行身份、健康和能力检查，确认 HTTPS 上认证的 `artexseo-bridge/2` challenge 成功，并对比同一专用凭据的 WordPress REST 当前用户 ID。
5. 记录 `site_id`、`connection_id`、`remote_site_identity`、`profile_hash` 和 `profile.identity.user_id`。核对站点登记、Bridge 身份、连接记录和待启用策略一致，`revision` 与当前已验证的连接一致。记录 WordPress、PHP、数据库、Bridge 版本，并在实际探测中确认 `draft_creation`、`title_update`、`content_update`、`conditional_update`、`independent_readback` 和 `revisions`。能力未验证或身份、修订改变时停止写入并重新核对。
6. 在获准窗口内仅为此实例配置 `ARTEX_SEO_WORDPRESS_WRITE_PILOT=1` 和 `ARTEX_SEO_WORDPRESS_PILOT_FILE`。策略中的 `site_id`、`remote_site_identity`、`credential_reference`、`verified_capability_profile` 依次绑定连接的站点、安装 UUID、连接 ID 和能力摘要。`allowed_statuses` 只含 `draft`，`allowed_actions` 限 `create_body_draft`、`update_title`、`update_body_blocks`，沿用获准的单次和每日动作额度。首次执行由现有账本绑定该试点身份。凭据只通过私有部署配置和受控表单传递，Application Password、Bridge Key、数据库密码、Cookie 与认证头均不得进入证据或 Git。

## B · 创建一篇真实草稿

1. 从获准的站点 SEO Task 生成只含试点数据的正文提案。通过 Independent QA 并发起 `Approval@1`，由另一名具备审核权限的个人批准。
2. 由站点 Owner 按当前审批版本执行 Preflight，确认站点、路径、`create_body_draft`、批准字段和执行摘要，然后通过产品确认执行。保留这次执行 ID 和幂等记录，响应中断时按失败处理流程核查。
3. 用独立 WordPress REST GET 确认归属专用用户、状态为 `draft`。记录 Post ID、受控草稿链接、标题、正文指纹、批准人和审批 ID/版本、执行 ID、远端回执以及 UTC 时间。

## C · 在第二个审批下修改标题和正文

1. 把该草稿的当前对象、原始 `title.raw`、`content.raw`、版本和修订纳入 ARTEXSEO 证据。使用新提案或提案修订与独立 QA，创建第二个独立审批。审批内容明确包含同一草稿的标题和指定 Gutenberg 正文块。
2. 用当前版本预检，核对批准的动作、目标、前后哈希和 CAS 版本。执行后核对同一 Post ID、`before_version`、`after_version` 及实际 `remote_revision_id`，草稿状态必须保持 `draft`。
3. 独立查询 `GET /wp-json/wp/v2/posts/{id}?context=edit` 和 `GET /wp-json/wp/v2/posts/{id}/revisions/{revision}?context=edit`。比较字段前后指纹、原始 Gutenberg 字节、修订的父对象，并确认非批准内容未变化。字段指纹使用原始 UTF-8 的 SHA-256，动作组合指纹使用 Bridge 的 `FieldsHash`。保留 REST 回读时间与脱敏响应。 [WordPress 修订 API](https://developer.wordpress.org/rest-api/reference/post-revisions/)

## D · 条件撤回

用 C 的真实执行回执打开撤回。确认执行已独立回读为 `verified`、原审批仍有效、草稿当前版本与回执一致、每个现值等于原批准的写入值。通过原执行记录发起条件撤回，记录撤回执行 ID、原执行 ID、回执和状态。使用独立 GET 逐项核对原批准字段恢复，未批准字段和 Gutenberg 其他内容保持原样。草稿保留，不执行删除或发布。

## E · 人工编辑冲突

记录人工编辑前可通过预检的版本和计划。由获准的操作者在 WordPress 后台更改同一测试草稿中一处专用文字，独立 GET 确认新版本和人工编辑内容。使用编辑前的审批快照发起预检或条件修改，期望收到版本冲突。核对人工编辑保留、Bridge 未增加内容写入，保存 HTTP 结果、前后版本、回执及 ARTEXSEO 审计引用。人工编辑在写入统计中单列。

## F · 对账、停用和收尾

1. 逐个按原执行 ID 查询远端回执，并与 ARTEXSEO 执行、审批版本、站点、连接修订、对象和独立回读结果对账。检查不存在 `unknown`、`partial` 或仍待核对的派发。
2. 关闭试点写入配置。只有另有明确清理授权时，才由 WordPress 管理员在专用站处理测试草稿。清理有单独的审核记录，Bridge 不获得删除能力。
3. 在 ARTEXSEO 停用试点连接，在 WP 撤销专用 Application Password，移除试点的专用密钥配置引用。核对试点不可再派发，保留原连接、审批、回执与审计。将脱敏结果存放在获准的证据位置。

### 失败处理与回退

| 发现 | 操作 |
| --- | --- |
| 证书、DNS、身份、能力、连接修订或审批校验异常 | 停止新派发，核对实际配置和获准范围。依正常链路重新验证、重新审批，再恢复试点 |
| 连接超时或结果未知 | 保留凭据供只读对账。按原执行 ID 查 Bridge 回执、查询原 WordPress 对象和修订，使用 ARTEXSEO 的 Reconcile。禁止换执行 ID 重发。在结果明确前保持 BLOCKED |
| 字段或版本已被他人改动 | 停止撤回和写入，保留人工编辑与冲突证据。由站点所有者决定下一次获准处理 |
| 已确认写入需回退 | 使用验证过的原执行回执做条件撤回。如果条件不满足且确需恢复，由获准管理员按备份恢复专用站，保留执行记录和差异 |

## 证据记录格式

每次会话记录受测 Commit SHA、测试编号、授权引用、专用 Origin、任务/提案/独立 QA Task 与 Stage、操作者与审批者标识、环境版本和时钟检查结果。连接登记另记五项身份、连接修订、HTTPS/DNS 验证和探测能力。每一次执行或拒绝填写一行。密钥和认证材料只保存在受控密钥存储。

| 步骤和 UTC 时间 | 审批 ID/版本与执行 ID | Post ID/草稿链接、标题 | 字段前后 SHA-256 与前后版本 | 独立 GET/远端 revision ID、回执与审计引用 | 结果及实际写入 |
| --- | --- | --- | --- | --- | --- |
| B 草稿创建 | 待实测 | 待实测 | 待实测 | 待实测 | 未执行 |
| C 内容修改 | 待实测 | 待实测 | 待实测 | 待实测 | 未执行 |
| D 条件撤回 | 待实测 | 待实测 | 待实测 | 待实测 | 未执行 |
| E 人工编辑与冲突 | 待实测 | 待实测 | 待实测 | 待实测 | 未执行 |
| F 对账与收尾 | 待实测 | 待实测 | 待实测 | 待实测 | 未执行 |

按实际远端变更统计，分别列出 Bridge 草稿创建、修改、撤回和人工编辑、清理。将配置与凭据管理操作单列，重复响应按同一执行 ID 对账。缺少证据、出现未知结果或发生未经授权写入时维持 BLOCKED。

保留常规七个 GitHub Actions 作业，`wordpress` 继续使用隔离 fixture。外部专用站凭据和外部写操作不进入常规 CI。WRT-30 由获准人员在专用站手动验收，完成 A 至 F 的实际证据和回执对账后才能将其改为 PASS 并满足进入 R5 的放行条件。
