# 03 SEO 业务替换与保留矩阵

## SEO 领域能力

以下接口及数据在冻结前开发提交存在。每个现有领域合同随适配迁移，通过原用例和跨层回归验收。

| 能力 | 现有源码及真实接口 | 数据对象 | 现有测试 | 目标及风险 |
| --- | --- | --- | --- | --- |
| 站点、页面、公开只读采集、技术诊断 | `internal/seo/http.go` 的 `GET /api/seo/v1/sites`。`internal/seo/collection.go`、`collection_store.go` 固定 URL 和页面版本，`findings_store.go` 持久化问题与证据 | `seo.sites`、`seo.site_profile_versions`、`seo.pages`、`seo.page_versions`、`seo.issues`、`seo.evidence` | `internal/seo/site_registry_test.go`、`collection_test.go`、`findings_test.go` | 复用已有采集和 HTML 解析为站点限定工具。保留源 URL、版本、覆盖率和失败理由。 |
| GSC 与机会发现 | `internal/seo/gsc_http.go` 的站点属性授权与绑定，`gsc.go` 的 `authorized`，`gsc_sync.go` 的 `submitGSC`，`gsc_data_http.go` 的版本与分析窗口 | `seo.gsc_connections`、`seo.gsc_runs`、`seo.gsc_versions`、`seo.gsc_rows`、`seo.optimization_opportunities` | `internal/seo/gsc_test.go`、`gsc_sync_test.go`、`gsc_selection_test.go` | 保留只读 OAuth、站点 Property、游标和完整/部分窗口。共享调用只接收站点和可访问版本引用。 |
| 关键词、意图、SERP、竞品与内容简报 | `internal/seo/market_provider.go` 的 `MarketService.request`，`market_keywords.go`、`market_serp.go`、`market_research.go`，`market_http.go` 的 `market-sync/preview` 和 `market-versions` | `seo.market_runs`、`seo.market_attempts`、`seo.market_versions`、`seo.platform_connections` 的 `dataforseo` 修订 | `internal/seo/market_keywords_test.go`、`market_serp_test.go`、`market_research_test.go`、`market_store_test.go` | 保留现有简报的关键词、意图、更新目标 `page_id` 与页面证据关联。覆盖机会发现。独立蚕食分析流程与验收尚待确认。预算重试沿用同一台账。 |
| 来源、正文、新文与更新、独立质量检查 | `internal/seo/material_http.go`、`body_http.go` 的 `/api/seo/v1/sites/{site}/body-proposals`，`body_engine.go` 的 `generateBody`，`body_review.go` 的 `validateBodyReview` | `seo.material_sets`、`seo.material_versions`、`seo.body_proposals`、`seo.body_proposal_revisions`、`seo.body_proposal_qa` | `internal/seo/body_context_test.go`、`body_flow_test.go`、`body_review_test.go` | 将资料、正文、QA 当作领域阶段。保留内联来源、内容和输入指纹。作者输出与 QA 结果分开引用，模型失败继续保留证据。 |
| On-page 提案 | `internal/seo/proposal_http.go` 的 `/api/seo/v1/sites/{site}/proposals`，`proposal_engine.go`、`enhancement_engine.go` 的 `executeEnhancement`，`enhancement_http.go` 的站点 Enhancements | `seo.change_proposals`、`seo.change_proposal_revisions`、`seo.change_proposal_qa`、`seo.page_enhancements`、`seo.page_enhancement_revisions` | `internal/seo/proposal_flow_test.go`、`enhancement_fields_test.go`、`enhancement_upgrade_test.go`、`page_elements_test.go` | 现有提案合同支持 Title、Description、H1、Image Alt 及内链。`internal/seo/page_elements.go` 与 `internal/seo/source.go` 提供 Canonical、Robots 和 JSON-LD 观测证据。这三类字段的修改能力待独立定义和验证。 |
| 内链和页面关系 | `internal/seo/link_snapshot_http.go`、`enhancement_links.go`、`enhancement_link_inputs.go`，`enhancement_http.go` 的 `POST /api/seo/v1/sites/{site}/proposal-relations` | `seo.link_snapshots`、页面版本、Enhancement 修订、审批依赖 | `internal/seo/link_snapshot_test.go`、`enhancement_links_test.go`、`enhancement_overlap_test.go` | 保留来源页、目的页、锚文本、位置、重复与链接图版本。目标变化后重新预览及批准。 |
| SEO 审批 | `internal/seo/approval_http.go`、`approval_service.go` 的 `request`，`approval_decision.go` 的 `decide`。现有合同要求请求人与审批人为不同个人账户 | `seo.approvals`、`seo.approval_actions`、`seo.approval_decisions`、`seo.approval_events`、`seo.approval_decision_receipts`、站点成员资格 | `internal/seo/approval_workflow_test.go`、`approval_lifecycle_test.go`、`approval_reapproval_test.go` | 保留修订绑定、有效期、撤销、幂等、逾期和审计。注册 Agent 时禁止授予真实审批身份。 |
| 模拟和 WordPress 执行 | `internal/seo/approval_simulation_worker.go` 的模拟路径。`wordpress_http.go` 的 `wpPreflight`、`wpExecute`、`wpReconcile`、`wpRestore`，`wordpress_worker.go` 负责派发 | `seo.approval_executions`、`seo.cms_executions`、`seo.cms_execution_events`、`seo.cms_execution_dispatches`、`seo.cms_execution_receipts` | `internal/seo/approval_simulation_test.go`、`approval_simulation_recovery_test.go`、`wordpress_test.go` | 保留 CAS、租约、fence、独立回读和有条件撤回。目标权限见 [07 WordPress Bridge](07_WORDPRESS_BRIDGE_STANDARD.md)。 |
| 监控与尚未验证的专业工具 | GSC 同步、报告版本和机会发现有现有入口。`internal/seo/catalog.go` 的 `Catalog.Tools` 仅证明目录声明。GA4、Bing Webmaster、IndexNow、可运行 Image Generation 的专用通路未在审核范围找到完整的注册、适配、持久化和测试链 | 已有 `seo.gsc_versions`、`seo.reports`、`seo.report_versions`。`GA4` 等新增对象待需求和数据合同确认 | `internal/seo/gsc_analysis_test.go`、`findings_test.go`。新增能力待补独立验收 | 按真实覆盖显示来源状态，后续以批准的专项接入补足。IndexNow 等涉及外部提交时纳入对应授权和回执。 |

SEO 源码证据 [HTTP 入口](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/internal/seo/http.go) · [SEO Catalog](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/internal/seo/catalog.go) · [业务验收记录](https://github.com/antoinettebrya/ARTEXSEO/tree/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild)

## 22 个导航槽位

固定清单源于 `sidebar-items.ts`。R3 继续使用原 `AppSidebar`，由 `web/src/features/seo/console.tsx` 在同一 App Shell 内按固定路径显示 SEO 内容。下表顺序与组别按冻结基线保留。功能缺少成熟合同的槽位显示权限和接入状态。

| 组 | 原 ID | 固定路径 | SEO 内容与入口 |
| --- | --- | --- | --- |
| 1 | `dashboard` | `/dashboard` | 站点任务、机会和监控摘要，读取 SEO 报告及任务 |
| 1 | `chat` | `/chat` | 选定站点后录入自然语言目标，通过同一顶层 Task 入口提交 |
| 1 | `tasks` | `/function/tasks` | 一站一活跃顶层任务，展开子任务、计划、预算及结果 |
| 1 | `findings` | `/function/findings` | SEO 问题和机会，连接事实现有证据和建议 |
| 1 | `traffic` | `/function/traffic` | 站点搜索表现，先使用已经授权的 GSC 版本 |
| 1 | `commands` | `/function/commands` | SEO Tool 调用、WordPress 派发、回执、对账和撤回状态 |
| 1 | `llm-records` | `/function/llm-records` | 用量、固定模型版本和安全诊断 |
| 1 | `assets` | `/function/assets` | 登记网站、管理 Bridge 连接与凭据、查看能力、对象及修订 |
| 1 | `sync` | `/function/sync` | 页面、GSC、DataForSEO 同步与结果 |
| 1 | `workspace` | `/function/workspace` | 查看研究和提案，进入 WordPress 审批及预检 |
| 2 | `llm` | `/system/llm` | 原 ARTEX Profile 管理与 Model Pool |
| 2 | `agents` | `/system/agents` | SEO 角色、模型绑定与能力限制 |
| 2 | `mcp` | `/system/mcp` | 共用 MCP 连接管理和 SEO 数据 Adapter 状态 |
| 2 | `skills` | `/system/skills` | 已登记 SEO Skills 及可见性 |
| 2 | `tools` | `/system/tools` | SEO Tools 合同、权限与使用证据 |
| 2 | `notify` | `/system/notify` | 共用通知与 SEO 事件订阅 |
| 2 | `chat-bridge` | `/system/chat-bridge` | 受管渠道接入状态，复用共享连接和会话权限 |
| 2 | `intercept` | `/system/intercept` | SEO 执行策略及授权状态 |
| 2 | `asset-intercept` | `/system/intercept/assets` | 站点能力、写入限定与执行前检查结果 |
| 2 | `approvals` | `/system/intercept/approvals` | SEO 审批、版本和回执 |
| 2 | `logs` | `/system/logs` | 共用日志和按站点范围过滤的审计 |
| 2 | `settings` | `/system/settings` | 运行健康、身份权限、默认预算及接入状态 |

SEO 总览沿用原控制台的指标卡、时间选择、趋势图、近期活动和站点列表。首次打开汇总全部可见站点，管理员看到工作区全部站点，站点成员按现有授权范围查看。站点列表保留全部可见站点及明细入口，选择单站后切换汇总、趋势和活动。任务、页面、问题、机会、数据归档、提案、审批、报告、发布、模板及监控显示台账累计数。搜索和模型用量按所选时间窗统计。搜索图仅使用当前已授权来源的定稿 URL 级归档，区分有覆盖的空结果、局部覆盖和缺失日期。模型用量按已有共享任务用量记录统计。

启动隔离 PostgreSQL、ARTEX 服务和静态前端后，使用 Chrome 逐一验证了管理员和站点成员各 22 项的直达、刷新、顺序和高亮。键盘导航、移动端菜单和访客登录跳转通过。验收时成员只能列出获准的站点，访问其他站点返回 HTTP 404，访问管理员接口返回 HTTP 403。 [冻结导航定义](https://github.com/antoinettebrya/ARTEXSEO/blob/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85/web/src/navigation/sidebar/sidebar-items.ts#L67)

R3 的导航顺序和路径由 `web/scripts/seo-navigation.test.mjs` 纳入原前端检查。管理员使用原 LLM 管理和日志页面。站点成员可从同一导航读取其会员资格允许的记录，进入管理员专用槽位时显示权限状态。站点数据列表展示最近 50 条记录。

搜索表现显示已保存的 GSC 版本和日期窗口。同步与工作空间显示历史同步、报告和提案。通知和聊天渠道显示接入状态。R4-01 通过原站点成员权限接通 WordPress 审批、预检和执行记录。新站点目标仍由 Planner 处理。专业 Agent 编排、自动生成 WordPress 提案和独立 QA 的共享任务接线、通知和聊天渠道的 SEO 事件投递待后续实现。
