# R5-04 自动发布与持续监控

审查基线为 `cf1cf95cb09d24719731592bd31ea8b242e23c00`，开发分支为 `seo-rebuild`。该远端基线的七项 CI 已通过。R5-04 的完整验收在 R5-05 执行。WRT-30 保持 **BLOCKED**，本阶段外部站点实际写入 **0 次**。 [远端基线 CI](https://github.com/antoinettebrya/ARTEXSEO/actions/runs/46830457227)

## 调用链

| 场景 | 共享运行路径 |
|---|---|
| 新文章 | MasterAgent → Planner → 已注册 SEO 专业 Agent → Writer → Reviewer → 按需 Repairer → Final QA → AutonomousApproval@1 → 已签名 V3 草稿 → 同对象独立 REST 回读 → AutonomousRelease@1 → V3 草稿发布 → 远端回执和独立回读 |
| 已发布文章 | 原站点和页面版本 → WordPress 对象映射 → 同一编辑和 QA 链 → 校验专用账号所有权、已批准原文、当前远端版本和字段指纹 → AutonomousRelease@1 → V3 条件更新正文 → 远端修订和独立回读 |
| 条件恢复 | 原更新已独立验证 → 两次即时公网 HTTP 200 响应均出现空的主内容区域 → 检查原更新回执、当前修订和原字段指纹 → 单独签发恢复授权 → 回读确认精确恢复已绑定正文 |
| 持续优化 | 发布写入独立验证 → 原调度器提交同站点监控 Task → 归档页面和搜索证据 → 满足自动重新规划策略时提交该站点的新内容 Task → 完整编辑和审批链 |

发布阶段使用原共享任务的 Intent、Claim、Heartbeat、Deadline 和任务状态。发布与监控由确定性的后端阶段执行，并在原任务详情中展示。编辑阶段沿用原 ARTEX Agent Registry、Skills、Tools、MCP、LLM Profile、模型快照和回退。站点任务仍通过现有站点锁和队列受理，同一个站点只有一个活动顶层任务。

## 策略、额度与撤销

个人站点所有者在 `/function/workspace` 保存站点发布策略。每次修改产生独立版本。在内容任务受理时冻结适用策略。签发授权和派发前重新检查当前策略、所有者权限版本、站点范围、机器审批、QA 与 Profile 撤销、连接身份和凭据版本。终审、模型独立和独立回读是启用发布的必选约束。自动修复轮数继承 R5-03 内容策略。

额度按 UTC 日计算。草稿、发布、更新和条件恢复均计入站点写操作总量。恢复也计入更新额度。派发保留额度在现有站点事务锁内记录，结果待对账时仍占用额度。发布策略对自动内容调用计算单任务和站点每日 Token，并按冻结 Profile 最高相关费率保守计入成本。API 中 `max_daily_cost` 以百万分之一欧元计。无法确认价格或额度耗尽时暂停相应调用。

停用发布策略产生新的版本并撤销旧版待用发布授权。个人站点所有者也能撤销单条授权或查询待对账回执。远端提交检查短时签名和对象状态。已开始且已提交的远端操作继续保留回执。可以随时停止新派发，随后按原始操作 ID 核查结果。

## 协议及字段范围

`AutonomousApproval@1` 继续提供内容、来源和终审证据。`AutonomousRelease@1` 再绑定站点、任务、提案与策略版本、连接与远端安装、实际对象和修订、操作前后指纹、操作类型、幂等键及有效期。

Bridge V3 通过 `/wp-json/artexseo/v3/identity` 发现能力。独立的 `WordPressDraft@1` 在 `/wp-json/artexseo/v3/releases` 创建已审核草稿，随后通过 `WordPressPublish@1` 发布已回读的同一对象。更新仅面向专用账号拥有、通过同站点映射核对、能与原始采集逐字段核对的普通文章。新文章写入标题和所支持的 Gutenberg 正文。旧文章保留原标题与已发布状态，仅更新获准正文。版本指纹覆盖状态、作者、对象类型、父对象、路径、密码、标题、正文、修改时间及最新修订 ID。

V3 的正文范围是纯文本段落和 H2/H3。主题标题决定 H1 展示。SEO 描述、Canonical、Robots、Schema、图片 Alt 和内链继续作为建议。现有 V2 的个人授权与草稿能力继续使用原合同。 [Bridge 协议 Schema](../../integrations/wordpress/wordpress-publish.schema.json)

远端事务同时保存变更和幂等回执。同一个操作 ID 与相同载荷可读取原回执，载荷发生变化时拒绝。独立回读通过新的 HTTPS 请求获取受限的 V3 对象和修订指纹，同时使用 WordPress 原生 REST 核实文章状态与对象。发送结果未知时只读远端台账。缺少回执、连接已重置或回读冲突时保留原证据，并暂停该目标的后续发布。

## 专用试点配置

获得 WRT-30 专用测试站的实际通过证据和用户对发布的独立授权后，才可为该站部署 R5-04 放行配置。站点仍须满足 R4 的 HTTPS、单站安装、独立 Application Password 和 HMAC 密钥要求，并保留 WordPress 修订。 [R4 外部试点手册](R4_03_EXTERNAL_PILOT.md)

- WordPress 本地配置使用 `ARTEXSEO_BRIDGE_RELEASE_ENABLED`、逐条 `ARTEXSEO_BRIDGE_RELEASE_PATHS` 和可选 `ARTEXSEO_BRIDGE_RELEASE_RESTORE`。受支持的固定链接为 `/%postname%/` 或 `/%postname%`，核对路径尾斜杠与实际配置一致。
- 专用账号按需持有 `read`、`edit_posts`、`artexseo_release_posts` 和 `artexseo_update_published_posts`。使用独立角色，保留 WordPress 原生 REST 对发布、已发布编辑、删除和管理员操作的权限边界。 [WordPress 发布权限](https://developer.wordpress.org/reference/classes/wp_rest_posts_controller/handle_status_param/) · [WordPress 编辑权限](https://developer.wordpress.org/reference/functions/map_meta_cap/)
- ARTEX 部署端以 `ARTEX_SEO_WORDPRESS_RELEASE_PILOT` 和 `ARTEX_SEO_WORDPRESS_RELEASE_PILOT_FILE` 控制单站放行。文件由部署者以受限权限保管，须包含 `site_id`、`connection_id`、`connection_revision`、`remote_site_identity`、`profile_hash`、`capability_version`、`wrt30_evidence_sha256` 与 `authorized_until`。证据摘要由持有验收记录的部署者填写。账号密钥继续走原加密连接存储。

## 监控证据

首次检查在发布任务结束后由现有调度器受理。策略可增设 24 小时、7 天和 28 天检查。每次保存实际 HTTP 状态、最终 URL、标题、Canonical、Robots、可观察的正文和同站点链接、站点地图状态，以及 WordPress 版本、状态和回读指纹。GSC、DataForSEO 和获准的 MCP 数据沿用现有存档及连接，记录观测时间和版本。缺少可靠数据时维持未知，GSC 展示次数仅作为搜索表现证据。

自动重新规划需来自同一站点活跃 GSC 属性的两段相同长度、互不重叠并可核对的发布后日度数据。基线需达到最低流量，两段的展示和点击都需达到持续下降阈值，并且 WordPress 对象仍是预期修订。每次发布最多产生一个自动跟进任务，跟进任务沿用 R5-03 的授权、证据与终审流程。条件恢复由即时页面检查触发，搜索波动单独用于重新研究与规划。

## Migration 与验收入口

- `0034_autonomous_release.sql` 追加发布策略、操作和回执、撤销账本及确定性共享阶段。
- `0035_release_monitoring.sql` 追加发布监控的周期、共享任务、观察证据和跟进流水。
- `TestSEOReleaseBlockedBeforeWordPress` 检查共享审批后遇到 WRT-30 门禁、跨站访问和版本竞争。
- `TestWordPressR504` 由原 WordPress 隔离脚本执行，复用固定 WordPress、PHP 和 MariaDB 环境，并使用独立发布账号。涵盖签名篡改、过期、响应丢失、标准 REST 权限、幂等、修订、共享发布与监控、并发 CAS、条件恢复和人工编辑冲突。完整 Go、Race、WordPress 和 Chromium 结果在 R5-05 记录。

已有任务、审批、历史回执和 0001–0033 Migration 继续保留。工作区和任务详情沿用原导航槽位。完整 R5 验收与外部试点各有独立证据。

## 本地验证

Go 构建和 vet、PostgreSQL 定向回归、前端 TypeScript 与生产构建、PHP 8.3 语法和三个 Bridge Schema 均通过。定向隔离验收覆盖真实 WordPress 草稿、发布和响应丢失恢复、同 ID 幂等、原生 REST 权限限制和共享任务即时监控。外部站点和真实搜索数据源留待各自的授权验收。

## 修改文件

本阶段涉及 46 个文件。

### 基线和架构文档

- `AGENTS.md`
- `docs/architecture-freeze/07_WORDPRESS_BRIDGE_STANDARD.md`
- `docs/architecture-freeze/11_IMPLEMENTATION_ROADMAP.md`
- `docs/architecture-freeze/R5_04_AUTONOMOUS_RELEASE.md`

### 数据库和共享任务

- `db/seo_autonomous_approval.go`
- `db/seo_autonomous_policy.go`
- `db/seo_autonomous_workflow.go`
- `db/seo_migrations/0034_autonomous_release.sql`
- `db/seo_migrations/0035_release_monitoring.sql`
- `db/seo_release.go`
- `db/seo_release_monitor.go`
- `db/seo_release_policy.go`
- `db/seo_release_policy_test.go`
- `db/seo_release_workspace.go`
- `db/seo_tasks.go`
- `db/seo_wordpress.go`
- `db/seo_workflow.go`
- `db/seo_workflow_control.go`
- `db/seo_workflow_runtime.go`

### WordPress 插件、协议和隔离验收

- `integrations/wordpress/artexseo-bridge/artexseo-bridge.php`
- `integrations/wordpress/artexseo-bridge/release.php`
- `integrations/wordpress/test/go-results.py`
- `integrations/wordpress/test/isolated.sh`
- `integrations/wordpress/test/schema.py`
- `integrations/wordpress/wordpress-publish.schema.json`
- `internal/wordpress/release.go`
- `internal/wordpress/release_monitor.go`
- `internal/wordpress/release_monitor_test.go`

### 服务端

- `server/engine.go`
- `server/scheduler.go`
- `server/seo_autonomous.go`
- `server/seo_autonomous_test.go`
- `server/seo_release.go`
- `server/seo_release_monitor.go`
- `server/seo_release_unit_test.go`
- `server/seo_release_workspace.go`
- `server/seo_tasks.go`
- `server/seo_wordpress_release_test.go`
- `server/seo_workflow_worker.go`
- `server/server.go`

### 界面和词典

- `web/src/features/seo/autonomous-release.tsx`
- `web/src/features/seo/console.tsx`
- `web/src/features/seo/tasks.tsx`
- `web/src/features/seo/workflow.tsx`
- `web/src/i18n/locales/tr.json`
- `web/src/i18n/locales/zh-CN.json`
