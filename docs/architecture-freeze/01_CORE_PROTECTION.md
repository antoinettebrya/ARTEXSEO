# 01 原 ARTEX 核心保护清单

**状态**　Phase AF 架构基线，2026 年 12 月 1 日。

**证据**　`seo-rebuild` 从原始 `main@e5c7bfc` 建立。冻结前的 SEO 对照版本为 `seo-autopilot-v1@86c6051`。完整提交和核验方法见 [12 审计验收](12_ARCHITECTURE_VALIDATION.md)。表中的源码和测试路径都相对于源仓库根目录。

## 保护边界

| 保持的能力 | 现有入口和调用关系 | 持久对象 | 现有回归证据 | 目标及改动风险 |
| --- | --- | --- | --- | --- |
| App Shell、布局、表单、响应式侧栏 | `web/src/navigation/sidebar/sidebar-items.ts` 的 `sidebarItems` 由 `AppSidebar` 传给 `NavMain`。`web/src/app/(main)/layout.tsx` 使用原 Shell，SEO 模式将内容替换为 `SEOFoundation` | 导航为代码定义。账户偏好和站点信息依各自读取合同 | `web/scripts/i18n.test.mjs` 检查翻译字典。历史 LLM-R01 检查 22 项 ID、路径和顺序 | 固定两组 10＋12 项及原布局。路由改派须分别覆盖直达、刷新、个人会话、桌面和移动端。 |
| Master、Planner、Worker、会话 | `server/task_llm.go` 组装 `agent.NewMainAgent`、`NewPlanner`、`NewWorker`。`agent/mainagent.go` 的 `Chat`、`agent/planner.go` 的 `Plan`、`agent/worker.go` 的 `Execute` 调用共用会话机制。`agent/session.go` 管理会话上下文 | `public.main_sessions`、`public.explorations`、`public.exploration_nodes`、原有 transcript 存储 | `agent/session_test.go` 检查恢复、损坏记录与会话身份。`server/planner_quiet_test.go` 检查 Planner 触发 | 复用生命周期、上下文和协作。以业务合同选择角色、提示词和工具。会话复用须保留站点与任务绑定。 |
| Agent 注册、提示词版本和权限 | `db/db.go` 的 `seedBuiltins` 写入默认注册，`db/config.go` 的 `ListAgents`、`CurrentPrompt`、`SetAgentLLMProfile` 提供读取和绑定，`server/server_mgmt.go` 的 `pgListAgents`、`pgSaveAgentConfig` 管理配置 | `public.agents`、`public.agent_prompts`、`public.agent_prompt_vars`、`public.agent_visibility` | `agent/assembly_test.go` 覆盖并发交换 hooks。`db/skill_visibility_test.go` 覆盖 Agent 的 Skill 可见性 | 增加 SEO 类型注册。默认种子、重启和导入都须服从业务准入，避免旧业务注册重新可运行。 |
| Task Runtime、FIFO、并发、暂停、恢复、Worker 租约 | `server/server.go` 的 `createTask` 调用 `Manager.CreateTaskWithOptions`。 `server/goals.go` 的 `reconcileConcurrency` 和 `server/scheduler.go` 调度顶层任务。`server/engine.go` 与 `db/exploration.go` 负责 Intent 的领取、续租和提交 | `public.tasks`、`public.exploration_nodes`、`public.scheduler_state`。排队和 Intent 租约是两个层级 | `db/task_queue_test.go`、`server/task_admission_test.go`、`db/intent_claim_test.go`、`server/engine_cancelcause_test.go` | SEO 接入这套队列和 Worker。扩展业务类型与站点准入，保留 FIFO、恢复和超时。旧任务恢复须先判定业务可运行性。 |
| LLM Profiles、Provider、Model Pool 和用量 | `db/config.go` 的 `SaveProfile`、`ProfileByID` 与原 `/api/llm/profiles` 管理入口。`agent/provider.go`、`server/llmpool.go`、`llmpool/pool.go`、`llmpool/health.go` 负责请求、池和健康。`db/llm_usage.go` 读取用量、成本 | `public.llm_profiles`、`public.task_llm_profiles`、`public.llm_profile_health`、`public.llm_usage`、`public.llm_records` | `llmpool/pool_test.go`、`server/task_llm_rotation_test.go`、`server/task_llm_usage_test.go`、`agent/provider_responses_test.go` | 唯一模型写入口归原 Profile。补齐有版本的运行引用和紧急撤销。原调用方仍使用原有协议、流式请求和任务路由。 |
| Skills Registry、Loader、Executor | `server/pathconfine.go` 的 `loadSkillsConfined` 调用 `skill.LoadDir`。 `server/assembly.go` 为 Agent 装配 Registry，`server/server.go` 注册 `/api/skills` 管理入口 | 磁盘上的 `skills/*/SKILL.md`、`public.agent_skill_visibility`、`public.skill_usage` | `server/skill_upload_test.go`、`server/shipped_skills_test.go`、`agent/skill_index_test.go` | 新增允许的 SEO Skill 目录和绑定。保留路径约束、版本和用量。目录可读取与能力可执行须分别检查。 |
| Tools Catalog、Registry、Invocation | `agent/toolcatalog.go` 的 `BuiltinToolSeeds`、`SetToolResolve` 与 `server/assembly.go` 的解析装配结合。`db/tools.go` 的 `ListTools`、`GetTool` 提供已配置工具 | `public.tools`、`public.tool_usage`、`public.agent_visibility` | `agent/toolcatalog_test.go`、`server/worker_message_test.go` | SEO 注册类型化的工具合同，保留原解析与执行度量。历史记录、可展示目录、可执行授权各自校验。 |
| MCP 连接和发现 | `server/mcpdiscover.go` 的 `connectMCP`、`discoverAndCacheMCP` 与 `mcphttp.Client.Tools`、`Call`。`server/server.go` 注册 `/api/mcp` | `public.mcp_servers`、`public.mcp_tools_cache`、`public.agent_visibility` | `server/mcp_health_test.go`、`mcphttp/client_test.go` | 复用连接传输和发现。GSC、DataForSEO、WordPress 适配器继续执行自己的站点、预算和版本合同。 |
| 登录、Session、权限与审计 | `server/auth.go` 的 `requireAuth`、`verifyJWT`、密码版本与同源检查。`server/engine.go` 写 `AppendActivity`。`internal/seo/account_http.go` 的 `siteAuth`、`checkSitePermission` 实施站点权限 | `public.settings`、`public.activity`、`seo.accounts`、`seo.site_memberships`、`seo.account_sessions`、审批事件 | `server/auth_test.go`、`server/auth_epoch_test.go`、`internal/seo/approval_account_test.go` | 复用通用身份入口和审计，保留个人审批身份、成员资格和撤销。工作空间会话、展示身份和个人授权仍有独立约束。 |
| 配置、日志、数据库、Migration、密钥与错误 | `cmd/artex/main.go` 调用 `server.NewManager` 和 `server.New`。`db.Open` 连接 PG 并协调 Schema、Migration。`db/secrets.go` 的 `InitSecrets`、`sealSecret` 处理密钥和密文 | `public.schema_migrations`、`public.settings`、各加密列及原数据目录。`seo.schema_migrations` 由现有 SEO 执行器保存 | `db/migrate_test.go`、`db/secrets_test.go`、`cmd/artex/main_test.go` | 公共基础设施由 Shared Core 提供。已发布 SQL 和版本记录按字节保留。密文转换按两个旧加密合同解读后再封装，保留可回读证据。 |

## 改动合同

- 固定原菜单 ID、路径、组别、顺序，以及原表单、Shell、通用页面和交互。业务槽位采用 [03 替换矩阵](03_SEO_REPLACEMENT_MAP.md)。
- 保留已发布 Migration、原通用 API、登录和审计边界。共享代码确需扩展时，先给原调用路径补足或引用实际回归，再验证 SEO 路径。
- 保留已完成 SEO 领域合同。提案、审批和执行可以作为对共享运行时的领域扩展，具体见 [06 Runtime 统一](06_RUNTIME_UNIFICATION.md)。
- 通用鉴权、配置、调度、工具注册、模型和迁移的生产提供方各自唯一。旧数据与旧接口兼容层按 [08 数据兼容](08_DATA_MIGRATION_AND_COMPATIBILITY.md) 接入。

源码定位 [基线导航](https://github.com/antoinettebrya/ARTEXSEO/blob/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85/web/src/navigation/sidebar/sidebar-items.ts#L67) · [任务运行引擎](https://github.com/antoinettebrya/ARTEXSEO/blob/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85/server/engine.go) · [原数据库结构](https://github.com/antoinettebrya/ARTEXSEO/blob/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85/db/schema.sql)
