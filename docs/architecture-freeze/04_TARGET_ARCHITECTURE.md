# 04 ARTEXSEO 目标架构

本图为冻结设计。用户在原 App Shell 内选择一个网站，输入自然语言目标、预算和执行授权，再创建顶层 SEO Task。同一 `site_id` 允许一个活跃顶层任务。子任务按依赖和授权并行。

```mermaid
flowchart TD
    User["选择网站、目标、预算、授权"] --> Shell["ARTEX App Shell"]
    Shell --> Auth["Shared Auth、Session、权限、审计"]
    Auth --> Task["Shared Task Runtime"]
    Task --> Master["Master Agent"]
    Master --> Plan["Planner"]
    Plan --> Worker["Shared Worker、领取、续租、回收"]
    Worker --> Roles["SEO 角色与阶段合同"]
    Worker --> Model["ARTEX LLM Profiles、Model Pool、Provider"]
    Roles --> Reg["Shared Skills、Tools、MCP"]
    Reg --> Sources["GSC、DataForSEO、网页采集等 Adapter"]
    Roles --> Proposal["SEO 研究、正文、提案、独立 QA"]
    Proposal --> Approval["SEO Approval"]
    Approval --> Execution["SEO Execution Engine"]
    Execution --> Connector["WordPress Connector"]
    Connector --> Bridge["ARTEXSEO Bridge"]
    Bridge --> CMS["WordPress Core 与站点能力"]
    CMS --> ReadBack["独立回读、对账、条件撤回"]
    ReadBack --> Monitor["站点监控和后续机会"]
    Monitor --> Plan
    Task --> DB["共享 PostgreSQL 与 Migration"]
    Approval --> SEO["SEO 领域版本和审计"]
    Execution --> SEO
    SEO --> DB
    Auth --> History["受权历史只读视图"]
```

## 承载关系

| 层 | 冻结前的实现和接口 | 数据及测试 | 目标及风险 |
| --- | --- | --- | --- |
| App Shell 与 Auth | `web/src/app/(main)/layout.tsx` 已复用 Shell，以 `SEO_MODE` 选择 `SEOFoundation`，`server/auth.go` 与 `internal/seo/account_http.go` 分别提供现有登录和站点角色能力 | `public.settings`、`seo.accounts`、`seo.site_memberships`。`server/auth_epoch_test.go`、`internal/seo/approval_account_test.go` | 原 Shell 和共有会话能力作为产品入口。站点成员资格及审批者身份由领域约束保留，避免全局会话被误认为有单站写权限。 |
| 共用编排和模型 | `cmd/artex/main.go` 装配 `server.Engine`。SEO 现走 `cmd/artex-seo/main.go` 的 `NewEngine`、`NewNormaRunner`。两边共享部分 `llmconnect` 与 `llmpool` | `public.tasks`、`public.llm_profiles`、`seo.tasks`、`seo.platform_connections`。`server/task_admission_test.go`、`internal/seo/model_runtime_test.go` | 共享运行和模型配置入口。过渡时每个新任务只有一个调度拥有者，保存不可变任务模型引用。 |
| SEO 专业领域 | `internal/seo/http.go`、`roles.go`、`catalog.go` 及 P2/P3 专用处理器已具备版本化输入、产物与 QA | 保留 `seo.*` 业务数据及站点复合引用。`internal/seo/proposal_flow_test.go`、`approval_integration_test.go`、`market_research_test.go` | 将业务处理器接入 Shared Runtime。领域记录继续承担证据与审批语义，回执、版本、读写授权保持可追溯。 |
| 外部适配和执行 | `internal/seo/gsc.go`、`market_provider.go` 及 `wordpress_connector.go`。受控 WordPress 调用从 `wpPreflight`、`wpExecute` 到 Bridge 和回读 | `seo.gsc_versions`、`seo.market_versions`、`seo.cms_capabilities`、`seo.cms_executions`、回执。`internal/seo/gsc_sync_test.go`、`market_store_test.go`、`wordpress_test.go` | 共用工具管调用和审计，专用适配器管站点身份、OAuth/凭据、远端能力和数据版本。写入集中在 Execution Engine。 |
| 移除与历史 | `internal/seo/http.go` 的 `historyTasks` 已有旧任务索引，旧注册及旧工作流仍可在源树定位 | `public.tasks`、`public.activity`、`public.task_archives`、旧审批记录。`db/task_archives_test.go` | 保留可授权读取的历史。准入和执行规则排除旧业务的任何新任务、恢复和工具调用。 |

## 产品不变量

- 启动时由服务端校验网站身份、权限、预算和授权。计划与任务快照绑定当时数据源和模型版本。普通配置编辑适用于后续任务，紧急凭据撤销可使当前任务停止。
- 顶层任务先取得单站活动资格，再安排具有独立预算、依赖、输出和审计的子任务。跨站只有在独立授权合同明确站点范围时才能进入，当前单站默认合同不开放跨站。
- 站点权限由服务端和数据访问条件落实。Agent 仅能在允许的工具、范围和费用之内读取或提出改动。独立 QA 输出有自己的来源和版本。
- 审批绑定确切提案、数据和操作版本。执行前复核授权，提交后独立回读。后续监控阶段依据已取得的数据源权限进入同一个任务合同或下一轮任务。
- 现有 GSC、DataForSEO、WordPress 与公开页面数据是首批接入来源。GA4 等按实际能力与授权进入路线图，状态见 [03 业务替换](03_SEO_REPLACEMENT_MAP.md)。

迁移路径见 [05 模型统一](05_LLM_UNIFICATION.md)、[06 运行时统一](06_RUNTIME_UNIFICATION.md)、[08 数据兼容](08_DATA_MIGRATION_AND_COMPATIBILITY.md)。
