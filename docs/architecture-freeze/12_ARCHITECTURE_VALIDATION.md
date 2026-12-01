# 12 Architecture Freeze 1.0 只读审计与验收

**审计日期**　2026 年 12 月 1 日

**状态**　Phase AF，架构文档及静态证据。R1 待用户确认。 [架构决策记录](10_ARCHITECTURE_DECISIONS.md)

## 对照版本

| 项 | 核验结果 |
| --- | --- |
| 原始源码基线 | Phase AF 审计取样时，GitHub `main` 指向 `e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85`。本地 Git 对象和已冻结 ZIP 的 archive comment 对应该提交 |
| 冻结前开发版 | `seo-autopilot-v1@86c605161dce6b2886070d60a905edb3b40d662a` 是历史对照。完整历史已通过 Git bundle 恢复验证。远端旧分支已经移除 |
| 新工作分支 | `seo-rebuild` 从 `e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85` 创建。本轮交付为架构文档，业务源码与原始提交一致 |
| 提交关系 | GitHub 比较的 merge base 为原始基线，冻结前开发版领先 127 个提交、落后 0 |
| 完整文件差异 | 本地以两个精确 Git 树比较得到 377 个受影响路径，361 个新增、16 个修改，65,209 行新增、243 行移除。主要增加位于 `internal/seo`、Web、文档、集成和 `llmconnect` |
| 原核心证据 | 两树上的 `db/`、`server/`、`llmpool/`、`mcphttp/`、`skills/`、`config/` 一致。`agent/provider.go` 存在共享连接逻辑抽取，Web 层有 Shell/SEO 模式修改。核心文件差异范围与运行回归分别核验 |
| 数据库和导航 | 原 15 个 Migration 在两树中一致，开发树另有 27 个 SEO Migration。原有导航定义为两组 10＋12 项，三个证据位置为 `sidebar-items.ts`、`AppSidebar` 与 `SEOFoundation` |
| 交付位置与边界 | 12 份 Markdown 位于 `seo-rebuild` 的 `docs/architecture-freeze/`。审计依据为冻结源码、GitHub 读取结果和历史验收记录 |

版本来源 [原 main](https://github.com/antoinettebrya/ARTEXSEO/commit/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85) · [冻结前开发对照提交](https://github.com/antoinettebrya/ARTEXSEO/commit/86c605161dce6b2886070d60a905edb3b40d662a) · [两端比较](https://github.com/antoinettebrya/ARTEXSEO/compare/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85...86c605161dce6b2886070d60a905edb3b40d662a)

本地证据来自 2026 年 12 月 1 日冻结备份中的原源码包和 WordPress 阶段 Git 快照。该快照具有两个已核验的 Git 树。文件比较以 Git 对象为准，提交关系取 GitHub 比较结果。各文档提到的既有 SEO 实现以冻结前开发版为依据，可用已校验的 `seo-autopilot-v1.bundle` 和固定 SHA 重现。

## 18 项冻结验收

| # | 核对项 | 结论与证据 |
| --- | --- | --- |
| 1 | 哪些核心需保护 | 原 App Shell、Agent/Task、模型、Skills/Tools/MCP、Auth/审计、迁移和通用配置。 [01 保护清单](01_CORE_PROTECTION.md) |
| 2 | 核心实际位置 | `cmd/artex/main.go` → `server.NewManager`/`server.New`，`server.Engine`、`db.Open`、`agent.NewMainAgent/NewPlanner/NewWorker`、`sidebarItems`，其数据和测试逐项见 [01](01_CORE_PROTECTION.md)。 |
| 3 | 哪些业务退出 | 现有旧业务种子、任务、调度、恢复、资源、API、页面动作与 Prompt。运行准入、UI 和只读历史的验收分别见 [02](02_PENTEST_REMOVAL.md)。 |
| 4 | 哪些历史保留 | 原任务、审计、审批、关联会话、证据与归档引用。现有 `historyTasks` 只读索引，历史详情和授权待补验收。 [02](02_PENTEST_REMOVAL.md) · [08](08_DATA_MIGRATION_AND_COMPATIBILITY.md) |
| 5 | 冻结前的重复点 | `cmd/artex-seo/main.go` 的独立 Runner/Engine、`seo.agents` 与独立目录、`seo.tasks` 自身准入租约、平台模型配置、通用会话和 Migration/密文机制。 `llmconnect` 和 `llmpool.Registry` 已有部分复用。 [04](04_TARGET_ARCHITECTURE.md) · [09](09_DEPENDENCY_AND_RISK_MATRIX.md) |
| 6 | 哪些 SEO 保留 | 研究、页面和报告版本、资料与内容、QA、提案、内链、审批、执行、回读与 P2/P3 证据。 [03](03_SEO_REPLACEMENT_MAP.md) |
| 7 | 原 Profile 唯一来源 | `SaveProfile`、原 API、Pool 和 Provider 接统一版本读取。映射 `kind='model'` 修订，任务固定配置与紧急撤销分别控制。 [05](05_LLM_UNIFICATION.md) |
| 8 | SEO Task 映射 | `seo.tasks.id` 及其复合 FK 保留，新增可追溯且唯一的 `shared_task_id`，同站准入和队列采用共用事务边界。 [06](06_RUNTIME_UNIFICATION.md) · [08](08_DATA_MIGRATION_AND_COMPATIBILITY.md) |
| 9 | Agent 接入 | 由原 Task 的角色装配入口连接 `MainAgent`、`Planner`、`Worker` 和站点授权，绑定 `seo.agents` 历史角色修订。 [06](06_RUNTIME_UNIFICATION.md) |
| 10 | Skill 接入 | 复用 `loadSkillsConfined` 和 `skill.Registry`，用原 Agent 可见性与 Skill 用量。以 `agent/skill_index_test.go` 回归。 [06](06_RUNTIME_UNIFICATION.md) |
| 11 | Tool 接入 | `SetToolResolve` 和 `actool.CoreTool` 接已有 Adapter，维持权限与审计。用 `agent/toolcatalog_test.go` 及领域测试回归。 [06](06_RUNTIME_UNIFICATION.md) |
| 12 | GSC、DataForSEO | GSC `GSCService.authorized` 和数据窗口、Market `MarketService.request` 与预算/回执继续专用。 `gsc_sync_test.go`、`market_store_test.go` 提供已有回归位置。 [03](03_SEO_REPLACEMENT_MAP.md) · [06](06_RUNTIME_UNIFICATION.md) |
| 13 | Bridge 权限 | 受限 HTTPS、App Password、站点身份、字段白名单、版本与审计，执行从批准对象派发。 [07](07_WORDPRESS_BRIDGE_STANDARD.md) |
| 14 | P3-01 迁移 | 延续原 Connector、回执和 CAS。补标准逐动作绑定及有等价并发保证的 WordPress API 路径。WRT-30 待实际试点。 [07](07_WORDPRESS_BRIDGE_STANDARD.md) |
| 15 | P2/P3 数据防丢 | 现有 `seo.tasks`、提案与审批 FK、写入回执均在清单。按只读盘点、预览、恢复库演练和对账进行，保留原版本与身份。 [08](08_DATA_MIGRATION_AND_COMPATIBILITY.md) |
| 16 | 渐进切换和回退 | 角色模型、任务准入、注册与 Bridge 分阶段切换，每个运行只由一侧拥有。失败时恢复配套应用与数据库，对远端采用独立回执。 [09](09_DEPENDENCY_AND_RISK_MATRIX.md) · [11](11_IMPLEMENTATION_ROADMAP.md) |
| 17 | 证明只有一套 Core | 追踪入口、Provider、队列、Worker、Registry 到唯一实现。对生产配置、启动任务、数据库写入与外部调用用例做证据验收，具体门槛见下节。 |
| 18 | 证明原能力无退化 | 对照两端提交和现有原回归位置，执行阶段按变更范围核对同输入的原路径、UI 与性能。AF 证据含接口和测试检查，运行结果待实施阶段。 [01](01_CORE_PROTECTION.md) · [11](11_IMPLEMENTATION_ROADMAP.md) |

## 文档校验

交付目录包含指定的 12 份 Markdown。核对结果覆盖两个 Mermaid 图、18 项验收、原 22 项 ID/路径/顺序、文档间链接、固定提交中的源码与测试位置，以及 DDL 对象引用。

## 历史验证和本轮范围

- **原版工程测试**　`.github/workflows/ci.yml` 及 `db/migrate_test.go`、`db/intent_claim_test.go`、`server/task_admission_test.go`、`agent/session_test.go`、`llmpool/pool_test.go`、`server/auth_epoch_test.go` 给出回归入口。代码差异结果与已存在的用例只证明静态证据。
- **P2/P3 核心合同**　`.github/workflows/seo-foundation.yml` 包含 Go race、PostgreSQL、审批生命周期与模拟、Web 构建。 `internal/seo/gsc_migration_test.go`、`enhancement_upgrade_test.go`、`approval_migration_test.go`、`wordpress_test.go` 提供既有场景的测试位置。历史 P2-02F 按隔离 PostgreSQL、受控市场响应和脚本模型验证，P2-03D 检查执行模拟。历史受控用例依据所测环境和固定版本解释。 [P2-02F](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/P2_02F_VALIDATION.md) · [P2-03D](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/P2_03D_VALIDATION.md)
- **LLM-REUSE**　历史验收记录将 LLM-R01～R14 作为工程和试点证据，R14 在独立恢复库使用一个站点、一个页面和一个实际 OpenAI Chat 网关，记录 27/27 迁移与写入关闭。Responses 与 Anthropic 的实际供应商验收未运行，亦未完成 Ollama、Bedrock 和统一原 Profile 的目标。 [历史模型验收](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/LLM_REUSE_VALIDATION.md)
- **WordPress**　历史受测提交为 `b6ab32ab939bb2cfe9650f478cf5ef596ba2138a`。隔离的 WRT-01～29 通过，WRT-30 受阻，外部写入 0 次。GitHub 上对应的 `wordpress` 工作已完成且成功。 [历史 WordPress 验收](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/P3_01_VALIDATION.md) · [WordPress 工作流](https://github.com/antoinettebrya/ARTEXSEO/actions/runs/46391430010)
- **运行与数据范围**　本轮检查源码、测试定义、迁移约束和历史报告，未重跑业务测试或读取生产库。实际表计数、适用权限、FK、待对账写入和已施加版本等待目标实例的只读对账。

## 实施验收门槛

**统一性。** 对相同业务入口采样注册、提交、调度、模型选取、工具调用和审计轨迹。新模型配置只经原 Profile 写入，新任务只由原 Shared Runtime 领取，可执行角色及工具由原 Registry 提供。用站点/任务 ID 与模型修订核对「一次受理、单一拥有者、单次结算」。保留历史兼容读取和专用领域数据所需入口。

**核心回归。** 每次 Shared Core 扩展在原调用路径跑对应旧用例，再跑 SEO 回归。使用同输入、同持久状态和相同权限比对 API、队列、会话、模式、工具、Provider 参数、预算和审计。桌面及移动端核对原 22 项顺序与深链。对实际请求、P95 延迟、错误率、资源和额度作基线比较，发现退化按相应阶段回退。

**数据与外部写入。** 关联一致、数据可回读、两种身份不越权、密钥正常轮转和紧急撤销生效。WordPress WRT-30 需要已批准的真实专用站和独立的写后证据。验收前按 [08 数据迁移](08_DATA_MIGRATION_AND_COMPATIBILITY.md) 复核备份和回滚可用性。
