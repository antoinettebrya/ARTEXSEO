# 10 架构决策记录

**版本**　Architecture Freeze 1.0

**日期**　2026 年 12 月 1 日

**状态**　Phase AF 的架构决策基线。R1 需要用户确认。

## 决策

| 决策 | 冻结结论 | 已见证据、风险及验证 |
| --- | --- | --- |
| 保护原 ARTEX Core | 保留 App Shell、22 个菜单 ID/路径/顺序、通用 Task/Agent、LLM、Registry、MCP、权限、审计和数据库机制。Shared Core 扩展继承原 API 回归 | 原 Shell、`server.Engine`、`db.Open` 在 [01 核心保护](01_CORE_PROTECTION.md)。原行为包括会话、队列和 Provider，变更按原调用路径回归 |
| 退出渗透业务 | 面向客户的可运行注册、任务准入、导航、API、提示词、工具与调度均退出。历史任务、审计、审批与必要的历史读取保留 | `seedBuiltins`、`LoadExisting`、`historyTasks`、`public.tasks`、`intercept_pending`。风险为旧注册在重启时重新进入。见 [02 退出](02_PENTEST_REMOVAL.md) |
| 一站一顶层 Task | 每个站点同一时刻只运行一个顶层任务。子任务根据授权和预算动态组队，跨站须独立授权 | `seo_tasks_one_active_site`、`CreateTaskWithOptions` 和 Intent lease。计划使用可回溯的共享任务映射，见 [06 Runtime 统一](06_RUNTIME_UNIFICATION.md) |
| 唯一 LLM Profile | 原 ARTEX Profile 提供配置和管理，SEO 角色使用选择与版本引用。正常编辑固定旧任务，紧急密钥撤销优先 | `public.llm_profiles`、`seo.platform_connections`、`Task.RoleConfigs` 现状对照。模型旧修订须可回读。见 [05 模型统一](05_LLM_UNIFICATION.md) |
| 共用 Registry、专业 Adapter | SEO Agent、Skills 和 Tools 注册到原装配。GSC、DataForSEO、WordPress 各自保留授权、版本、能力和预算合同 | `SetToolResolve`、`loadSkillsConfined`、`discoverAndCacheMCP`、`gsc_versions` 及 `market_versions`。参见 [06 Runtime 统一](06_RUNTIME_UNIFICATION.md) |
| WP-001 | WordPress CMS 管理和写入通过 ARTEXSEO Bridge。批准、执行和读回在各自安全边界完成 | `wpPreflight`、`wpExecute`、现有 Bridge v1 和 `seo.cms_execution_receipts`。实际站点的授权写入继续以 WRT-30 为准。见 [07 Bridge](07_WORDPRESS_BRIDGE_STANDARD.md) |
| 保留 P2/P3 业务数据 | 领域表、审批和执行证据保持原身份与原版本。通过显式映射接入共享运行，不改已发布 SQL | 双 Schema Migration 账本、已存在的外键和 PostgreSQL 升级测试。回退时配对应用与数据库，保持两侧证据。见 [08 数据兼容](08_DATA_MIGRATION_AND_COMPATIBILITY.md) |

## 对现有系统的处理范围

| 处理 | 对象 |
| --- | --- |
| **保护** | 原 22 项菜单 ID、路径和顺序，原 UI 框架和交互，核心 API、通用 Agent/Worker、已发布 Migration、权限和审计 |
| **退出** | 旧业务专用 Agent、Skills、Tools、Prompt、可运行工作流、业务 API 和页面动作。SEO 独立通用模型写入口、并行调度器等在通过迁移验收后退场 |
| **替换** | 原业务内容槽位变为 SEO。`SEOFoundation` 的现有页面按原路径逐步接到共用 Task、Registry 与权限入口 |
| **复用** | Core Shell、主控/规划/Worker、原模型编辑与 Provider/Pool、身份入口、连接、配置与数据库技术 |
| **适配** | 站点权限和个人审批、SEO 角色合同、固定模型与预算、站点任务映射、GSC 与 DataForSEO 专业 Adapter、P3-01 Bridge |
| **保留** | 原任务/审批/审计历史，SEO 研究、内容、QA、提案、内链、审批、执行和回执，以及两侧数据迁移历史 |
| **重新开发** | 现有 Core/SEO 缺少的业务类型准入、不可变模型修订及撤销、共用任务关联与绑定、Bridge 逐动作验证缺项。GA4、Bing Webmaster、IndexNow、图像生成等待相应领域合同与批准 |

执行阶段和验收见 [11 路线图](11_IMPLEMENTATION_ROADMAP.md) 和 [12 审计验收](12_ARCHITECTURE_VALIDATION.md)。
