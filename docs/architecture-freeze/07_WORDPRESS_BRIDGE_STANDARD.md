# 07 WordPress Bridge 标准 · WP-001

**正式名称**　ARTEXSEO Bridge。适用于所有由 ARTEXSEO 管理 CMS 对象或执行写入的 WordPress 站点。公开网页采集使用站点级只读工具。

## 冻结前 P3-01 和目标边界

| 环节 | 已核验的代码和接口 | 数据及测试 | 标准要求与差项 |
| --- | --- | --- | --- |
| 连接、健康、站点身份 | `internal/seo/wordpress_connector.go` 的 `HealthCheck`、`GetSiteIdentity`、`DiscoverCapabilities`。插件 `integrations/wordpress/artexseo-bridge/artexseo-bridge.php` 的 `GET /wp-json/artexseo/v1/identity` 返回独立远端身份、协议和部分能力 | `seo.cms_connections`、`seo.cms_capabilities`。`internal/seo/wordpress_test.go` 的 `TestWordPressConnectorBoundary`、`TestWordPressContainer` | 每站通过 HTTPS 和专用 Application Password 使用最小权限账户。绑定 Origin、远端身份、用户、Bridge 合同版本和能力修订。现有插件明确限定单站试点用户，新增部署形态需独立验证。 |
| CMS 读取 | 同一 Connector 的 `ReadPost`、`ReadPage`、`ReadMedia`、`ReadRevisions`、`ReadBack` 使用受限的 WordPress REST 读取 | `seo.cms_objects`、`seo.cms_object_versions`。现有 WordPress 容器验收 | 站点对象管理建立可审计的能力档案。标准能力包含读取 Post、Page、Media、Revision，回读走独立请求。公开页面采集仍可去掉 CMS 凭据。 |
| 审批、预检、派发 | `internal/seo/wordpress_http.go` 在站点审批路由的 `/wordpress` 子路径暴露工作台、`preflight`、执行及恢复。`wordpress_execution.go`、`wordpress_worker.go` 校验操作者、批准版本、能力、租约和 fence | `seo.approval_events`、`seo.cms_executions`、`seo.cms_execution_events`、`seo.cms_execution_dispatches`。`internal/seo/approval_workflow_test.go`、`wordpress_test.go` | Master 交付计划，只有 Execution Engine 经 Connector 获取写入能力。现有白名单支持限定的草稿和条件字段更新。内链写入须绑定通过审批的具体位置及目的页版本。 |
| 远端 Apply 和回执 | 当前插件有 `POST /wp-json/artexseo/v1/executions` 和 `GET /wp-json/artexseo/v1/executions/{id}`。现有 `wpMutation` 携带版本及 before/after，远端校验签名、请求身份、payload hash 与版本 | 远端带表前缀的 `artexseo_executions`，保存执行 ID、所有者、payload hash 和结果。P3-01 容器测试覆盖重复提交和版本冲突 | 标准按操作绑定 `action_id` 及 approved before/after hash。现有结构的动作和字段映射在主端 `wpPlan`，完整逐动作的远端验证需要版本化扩展。 |
| 对账与撤回 | `internal/seo/wordpress_readback.go` 的独立回读与 `reconcileExecution`，`wordpress_http.go` 的 `wpReconcile`、`wpRestore` | `seo.cms_execution_receipts`、远端回执、对象版本和关联父执行。历史 WRT-21 验证编辑后拒绝覆盖 | 回执和独立回读一致后确认写入。丢失响应先查执行状态和对象证据。撤回时比较现值与批准后指纹，其他编辑已发生时记录冲突并保留编辑。 |

应用密码用于通过 HTTPS 认证。自定义 REST 端点应同时校验用户权限、站点绑定与作用域，原生 WordPress 权限仍适用。 [WordPress REST 认证](https://developer.wordpress.org/rest-api/using-the-rest-api/authentication/#basic-authentication-with-application-passwords) · [自定义端点和权限回调](https://developer.wordpress.org/rest-api/extending-the-rest-api/adding-custom-endpoints/#permissions-callback)

现有插件在 `artexseo_bridge_apply` 内通过固定 SQL 和事务进行对象更新与回执保存。目标标准中 CMS 对象操作使用 WordPress Core/已验证的官方 REST 能力，运行时始终保持条件比较、并发安全和独立回读。同一 Bridge 协议下扩大能力前，要证明等价的对象检查、持久回执和与编辑者并发时的行为。达不到这一保证的操作报告为 `unsupported`。插件自己的回执存储与 CMS 对象操作按各自合同处理。

## 目标合同

- 路径为 Master → SEO Execution Engine → WordPress Connector → HTTPS → ARTEXSEO Bridge → WordPress REST/Core。Bridge 是受限执行组件，允许的能力为健康、站点身份、能力发现、读对象与修订、草稿、批准字段/内链、执行、独立回读、对账和条件撤回。Bridge 能力面只包括已验证的操作。
- 每次写入固定 `execution_id`、`approval_id`、`approval_version`、`action_id`、目标对象身份、`expected_before_hash`、`approved_after_hash` 和 `payload_hash`，并保留站点、连接/能力修订、租约/fence 及已有版本条件。新建草稿使用审批绑定的创建语义和幂等键，回执记录实际对象 ID。哈希基于版本化的字段规范与稳定序列化。
- 服务端审核批准状态、有效期、操作人、作用域、远端站点与对象权限。远端按批准范围执行。同一执行和同一 payload 可取回既有结果，变更 payload 或超龄执行返回冲突或失效。签名、App Password 和密钥从日志、快照和回执中脱敏。
- WordPress Core、Gutenberg、Yoast SEO、Rank Math、AIOSEO 及其他插件按 REST Schema、字段权限和实际回读发现能力。插件未注册字段、无法条件更新或无法独立回读时返回 `unsupported`。只读状态、预检和执行权限分别存在。
- 通用 Shell、SQL、文件操作和 PHP 执行不进入 Bridge API。发布、删除等额外 CMS 操作只能凭专门授权和经过验证的新合同进入能力表。WP-001 的具体新增路由和 Schema 在 R4 定稿。

## P3-01 迁移与验证

1. 锁定现有 P3-01 的 Go 处理器、`integrations/wordpress/wordpress-write.schema.json`、插件版本、回执 Schema 与历史数据。用现有 Connector 的身份和能力发现建立兼容表。旧 v1 回执和历史审批继续读原结构。
2. 在隔离站点以新旧协议并行验证只读能力和预检。一份审批只由选定协议派发。旧版本写入切换前处置 `dispatching` 和 `unknown`，核对远端回执。
3. 在批准的试点上依序验证草稿、字段、内链、独立回读、版本冲突、丢失响应、复用执行 ID、撤回和与编辑者并发。权限、签名、错站、失效审批及不支持字段的用例保持外部写入次数为零。
4. 在 R4 完成版本协商、业务回归、真实专用站授权和 WRT-30，再开放更多站点。回退先暂停派发并保留两侧回执，按原协议对未知结果进行对账。只有版本仍匹配时经审批进行条件撤回。

历史记录显示 WRT-01～29 通过，WRT-30 外部站受阻，外部写入 0 次。GitHub Actions 的 `wordpress` job 状态另行核实为 `success`。该证据属于历史版本，AF 未安装 Bridge 或重放写请求。 [P3-01 验收](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/P3_01_VALIDATION.md) · [历史 CI](https://github.com/antoinettebrya/ARTEXSEO/actions/runs/46391430010)
