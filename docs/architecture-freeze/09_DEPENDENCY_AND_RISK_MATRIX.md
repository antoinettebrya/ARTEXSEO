# 09 依赖、风险及回退矩阵

左图来自冻结前开发提交，右图为目标依赖。P2/P3 的版本与授权贯穿两种接线。

```mermaid
flowchart LR
    subgraph Current["冻结前的依赖"]
        App["原 App Shell"]
        SA["SEOFoundation"]
        CLI["cmd/artex-seo"]
        Eng["SEO Engine、Catalog、NormaRunner"]
        Common["llmconnect、llmpool.Registry、Norma"]
        Lib["原 server.Engine"]
        Data["P2 数据和审批处理器"]
        WP["P3 Connector、Bridge 和回执"]
        App --> SA
        SA -->|SEO HTTP API| CLI
        CLI --> Eng
        Eng --> Common
        Lib --> Common
        Eng --> Data
        Data --> WP
    end
    subgraph Target["目标依赖"]
        UI["原 App Shell 和身份入口"]
        Core["共享 Task、Agent、Provider、Registry"]
        SEO["SEO 合同、角色、证据和 QA"]
        Read["GSC、DataForSEO、页面等 Adapter"]
        Write["审批、Execution、Bridge"]
        DB["共享数据库基础设施和领域表"]
        UI --> Core
        Core --> SEO
        Core --> DB
        SEO --> Read
        SEO --> Write
        Write --> DB
    end
```

`llmconnect` 在冻结前开发版本抽取共用的 BaseURL、SDK 参数等逻辑。原 `server.Engine` 构建原 Agent Provider 后间接使用抽取逻辑，SEO 还通过该包构造自己的有界非流式 Provider。现有 P2/P3 接线见 `cmd/artex-seo/main.go`、`internal/seo/http.go` 与 `internal/seo/wordpress_http.go`。

## 风险与回退

| 级别 | 风险及依据 | 数据、真实入口和测试 | 推进证据和回退动作 |
| --- | --- | --- | --- |
| 高 | Runtime 汇合期间同时派发任务 | `public.tasks`、`seo.tasks` 的活跃站点索引。 `server/goals.go` 的 `reconcileConcurrency`、`internal/seo/engine.go` 的 `enqueueTask`。`server/task_admission_test.go`、`internal/seo/postgres_test.go` | 原新入口明确分流，每任务一个拥有者，以并发和中断用例确认。出现重复或失去续租时暂停新分派，按 ID 和 token 对账后回到拥有原任务的一侧。 |
| 高 | 旧业务经注册、恢复、MCP、自定义绑定或提示词重新进入 | `db/db.go` 的 `seedBuiltins`、`server/assembly.go`、`server/manager.go` 的 `LoadExisting`。`public.agents/agent_prompts/tools/agent_visibility`。`agent/toolcatalog_test.go`、`server/shipped_skills_test.go` | 部署前证实 SEO 的服务端 allowlist、启动与恢复限制。出现旧注册可用或创建旧任务时停用新版 SEO 入口，恢复经过隔离验证的发布。 |
| 高 | 模型普通编辑影响固定任务，或紧急撤销未生效 | `public.llm_profiles`、`seo.platform_connections`、`seo.tasks.record`。`SaveProfile`、`freezeRole`、`pinnedProvider`。`internal/seo/model_platform_reuse_test.go`、`model_runtime_test.go` | 对两种更新语义做相反场景验证，分别核对候选、配置与密钥引用。失败时停用新解析器，按未出站和已出站分组对账，配套回退模型配置与数据库。 |
| 高 | 身份串站或越权批准 | `server/auth.go` 的 `requireAuth`、`internal/seo/account_http.go` 的 `siteAuth`、`approval_decision.go` 的 `decide`，`seo.site_memberships`、`seo.approval_decisions`。`server/auth_epoch_test.go`、`internal/seo/approval_account_test.go` | 目标验证隐藏入口、刷新、个人身份、操作者位及跨站引用。失败时收回新版本会话或路由、停止写入、保留审计。 |
| 高 | 生产库版本不兼容或历史证据丢失 | `db/migrate.go` 和 `internal/seo/postgres.go` 的双账本。`seo.tasks` 的下游 FK 与 `seo.cms_execution_receipts`。`db/migrate_test.go`、`internal/seo/approval_migration_test.go`、`gsc_migration_test.go` | 恢复演练核对数据、迁移、归档以及密钥。切换失败使用配套的旧应用和恢复库。升级库只读保留，按版本和回执补对账。 |
| 高 | Bridge 更新覆盖编辑者、丢失回执或写错站 | `WordPressConnector.DiscoverCapabilities`、`wpExecute`、`reconcileExecution`、插件 POST 执行入口。`seo.cms_executions/dispatches/receipts`、远端执行账本。`internal/seo/wordpress_test.go` | 阻止错站、错版本和未知结果重发。出错暂停写入，读取远端并匹配批准前后值。状态仍匹配才允许按条件撤回。 |
| 中 | 新配置令费用翻倍、限速偏差或重复重试 | `llmpool.Pool`、`NormaRunner`、`MarketService.request`。`public.llm_usage`、`seo.market_attempts`、任务用量证据。`llmpool/pool_test.go`、`internal/seo/model_probe_test.go`、`market_store_test.go` | 对照相同任务样本的请求量、错误率、延迟、额度和资源。失败回到原队列或已验证 Provider，保留超时和已结算回执。 |
| 中 | 原 22 项路径、权限或 UI 回归 | `sidebarItems`、`AppSidebar`、`SEOFoundation`。服务端站点成员资格、会话与模式。`web/scripts/i18n.test.mjs` 与历史 LLM-R01 | 桌面、移动、登录、深链及角色测试。回退原已有 SEO 页面映射，复核直接访问旧业务写入口仍被拒绝。 |

所有生产回退先保护受影响的数据、密钥引用和远端回执。实际判定以已记录的对照样本、错误和资源指标为准。详细步骤见 [08 数据迁移](08_DATA_MIGRATION_AND_COMPATIBILITY.md)，正式启用顺序见 [11 路线图](11_IMPLEMENTATION_ROADMAP.md)。


## R4-02 Bridge 风险与验证

| 风险 | 控制 | 验证 |
| --- | --- | --- |
| V1 写请求启用旧路径 | V1 服务端写入入口统一拒绝，历史读取保留原认证 | 隔离 WordPress 上验证缺失、无效及有效站点配置和旧开关各状态 |
| 撤销或重审后选中旧批准人 | 当前状态和版本精确绑定批准决策、个人回执和有效成员资格 | V2 批准、V3 撤销、V4 历史样本及新授权检查 |
| 集成测试因缺失环境跳过 | `wordpress` 作业使用固定摘要的镜像，明确要求 HTTPS fixture 和 Chromium | CI 展示每项 PASS、FAIL、SKIPPED，必要测试缺失或跳过时失败 |
| 生产站点的插件和部署差异 | 生产写入开关保持关闭，专项检查经授权的专用测试站 | WRT-30 保持 BLOCKED，外部写入次数为 0 |
