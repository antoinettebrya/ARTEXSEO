# 06 Agent、Task、Skills 与 Tools 统一

目标是一个 Shared Task Runtime。SEO 保留领域模型、独立 QA、审批和 CMS 执行合同。代码位置、现状和回归入口汇总见 [01 核心保护](01_CORE_PROTECTION.md)。

## Task Runtime 状态和映射

| 项目 | 现有证据 | 目标做法与风险 |
| --- | --- | --- |
| 原版任务与队列 | `server/server.go` 的 `POST /api/tasks` → `createTask` → `server/manager.go` 的 `CreateTaskWithOptions`。`public.tasks.id` 为 bigint，`exploration_id` 必填且唯一，`queued` 和 `queue_mode` 区分排队与首次/恢复启动。原状态包含 `created/running/paused/done/failed/timeout` | 通过原入口扩展受验证的 SEO 任务类型与上下文。保持原状态合同，补足站点活动约束和业务类型判定。不可从名称或自填字段推断历史任务可调度。 |
| SEO 顶层任务 | `internal/seo/http.go` 的 `POST /api/seo/v1/tasks` 调用 `engine.go` 的 `Submit`/`submitScoped`。 `postgres.go` 的 `CreateTask`、`UpdateTask`、`RenewTaskLease` 和 `RetireExpired` 操作 `seo.tasks`，主键是文本。活跃站点唯一约束为 `seo_tasks_one_active_site` | 给 `seo.tasks` 添加可空且唯一的 `shared_task_id` 关联，部署同库时关联 `public.tasks.id`。创建入口验证 `site_id`，同一事务写共享任务、领域记录及幂等请求标识，提交后才可派发。历史未映射行依原 ID 只读。 |
| Worker 领取、续租和恢复 | `server/engine.go` 的 `claimNext`、`startClaimHeartbeat`、`claimSweepLoop` 和 `db/exploration.go` 的 `ClaimIntentToken`、`HeartbeatIntentClaim`、`SettleIntentClaim`。持久对象为 `public.exploration_nodes` 的领取、令牌和时间字段 | 每个专业阶段由 Shared Worker 领取，绑定 `shared_task_id`、`site_id`、角色版本、依赖与预算。超时提交须重新校验 token。SEO 旧顶层 `run_owner/lease_until` 在旧运行器退场前保留。 |
| 审批与 CMS 执行 | `internal/seo/approval_worker.go`、`approval_simulation_worker.go`、`wordpress_worker.go` 的领域生命周期、租约和派发，持久化在审批和 CMS 表 | 统一通用调度和重试入口。外部操作继续有审批版本、执行 CAS、fence、独立回读和恢复合同，处于未知结果的执行先对账。 |

状态投影以 Shared Task 的执行状态和 SEO 自身结果共同判定。原 `queued=true` 的排队状态投影为 SEO `queued`，运行投影为 `running`。原 `done` 可携带 SEO `completed` 或 `partial`。共享 `paused`、`failed`、`timeout` 原因应可读取，是否仍占站点活跃资格由冻结的领域状态合同决定。暂停期间维持活动资格，避免第二个任务抢占后与恢复相撞。现有 `seo.tasks.state` 枚举和约束需要兼容映射，先在 R2 使用旧客户端能识别的投影验证，再选择是否通过追加迁移暴露更细状态。WordPress 结果有独立状态和回执。

R2 回归使用以下位置。`db/task_queue_test.go`、`db/intent_claim_test.go`、`server/task_admission_test.go`、`server/engine_cancelcause_test.go`、`internal/seo/postgres_test.go`。补两个并发请求创建同站任务、重复提交、派发前崩溃、租约超时后旧 Worker 提交、暂停与取消、恢复只运行同站任务、软删除和归档对 FK 的影响。涉及审批的阶段还需 `internal/seo/approval_integration_test.go` 和 `wordpress_test.go`。

## Agent 注册与站点授权

现有 SEO 角色及其 `AllowedTools`、`AllowedSkills`、`ModelCandidates`、预算、超时和 `OutputSchema` 在 `internal/seo/roles.go`，配置和修订在 `seo.agents`。原端使用 `db/config.go` 的 `ListAgents`、`SetAgentLLMProfile` 及 `server/assembly.go`。R2/R3 扩展已注册角色的业务类型和约束，将可证明等价的 SEO 角色迁入同一装配入口，保留旧 role key、revision 与历史会话引用。

| SEO 角色 | 目标允许范围和输出 | 当前证据 |
| --- | --- | --- |
| Master 和 Planner | 解释目标，形成站点计划、依赖、Agent 分配和预算。不持有写站权限 | `roles.go` 中 `seo_master`、`seo_goal_analyzer`、`seo_planner`，现由 `Engine.execute` 编排。目标映射到原 `MainAgent` 和 `Planner` |
| Research、Keyword、Technical | 读取授权站点及指定研究资料，输出查询、意图、机会、技术证据及版本 | `seo_researcher`、`seo_technical`、市场和采集 Adapter。Keyword 可按任务拆为专门角色 |
| Content、On-page、Internal Link | 产出资料引用、正文、页面改进和有精确位置的内链提案 | `seo_content` 及 `body_engine.go`、`enhancement_engine.go`、`enhancement_links.go` 的现有合同 |
| Image | 输出图像简报、授权生成的资产引用及来源。生成和上传分别检查授权和预算 | 专用生产注册及生成通路待验证 |
| WordPress | 读绑定对象、版本和能力，生成提案或执行请求。站点写入从已授权 Execution Engine 派发 | `WordPressConnector`、现有审批处理器与 Bridge |
| Independent QA | 只读冻结输入和提案，产生独立结论、问题证据、版本和质量条件。以及时可用的 QA Profile 为准 | `seo_qa`、`validateBodyReview`、现有提案 QA |

每个角色需要稳定 ID、描述、Skill/Tool 绑定、允许与禁止动作、首选/备选模型、预算、超时、输出合同和 QA 要求。Planner 根据目标、证据和依赖选择角色，角色调用不得扩大任务站点范围。跨站能力需要明确任务合同，单站凭据不能由 Agent 自行切换。原版会话入口及持续性测试见 `agent/session_test.go` 和 `server/planner_quiet_test.go`。

## 接入共享 Skills、Tools、MCP

| 能力 | 现有接口与数据 | 接入和验证 |
| --- | --- | --- |
| Skills | `server/pathconfine.go` 的 `loadSkillsConfined`、`server/assembly.go`、`public.agent_skill_visibility` 和 `public.skill_usage`。现有 SEO `Skills()` 从 `roles.go` 给出描述 | 将关键词、意图、SERP、技术审计、内容简报、创作、更新、内链、Schema、图像简报、WordPress 内容和 QA 定义接入原 Registry。用 `agent/skill_index_test.go`、`server/skill_upload_test.go` 回归加载和可见性。 |
| Tools | `agent/toolcatalog.go` 的 `SetToolResolve`、`actool.CoreTool`、原 `public.tools/tool_usage`。SEO `Catalog.readTool` 现有实例负责领域输入 | 通过原 Invocation 包装安全 Adapter，工具合同声明输入、输出、权限、费用、超时、幂等、来源与失败语义。服务端从任务上下文解析站点，结果登记到共享调用审计及 `seo.tool_invocations` 证据引用。回归 `agent/toolcatalog_test.go`、`internal/seo/collection_test.go`。 |
| MCP 与数据 | `server/mcpdiscover.go` 的 `discoverAndCacheMCP` 与 `mcphttp.Client.Tools/Call`。GSC `GSCService.authorized` 管 OAuth 与版本。DataForSEO `MarketService.request` 及市场服务保存额度、重试与回执 | 是原有连接和发现的 SEO 业务扩展。GSC 的属性选择、窗口和版本，DataForSEO 的市场配置、去重和费用校验，WordPress 的能力和审批均留在专用 Adapter。用 `mcphttp/client_test.go`、`internal/seo/gsc_sync_test.go`、`market_store_test.go` 验证。 |

R2 在隔离环境以受限 SEO 相同输入验证新路径，原运行器在过渡期间只处理自有任务。生产启用之前完成 R3 的服务端准入和旧业务退出验收。详见 [02 退出范围](02_PENTEST_REMOVAL.md)、[11 路线图](11_IMPLEMENTATION_ROADMAP.md)。

## R2 隔离试跑

在单实例测试环境使用独立数据库或历史数据库副本，启动时设置 `ARTEX_SEO_SHARED_TASKS=1`。默认关闭。启用时按原文件名和校验值核对 SEO 迁移账本，再追加 `0028_shared_task_runtime.sql`。历史任务沿用站点和原任务 ID，未映射的记录只读。历史活动任务仍占用其站点名额，由原任务所有者处理。R2 的共享任务保留站点、任务和快照记录，取消后可继续通过站点路径读取。

用系统 LLM 页已有的 Profile 绑定 `seo_planner`。以下接口使用 ARTEX 管理员 JWT，通过 `Authorization: Bearer <JWT>` 请求头传递。

| 接口 | 输入或结果 |
| --- | --- |
| `POST /api/seo/v1/sites` | 在空库登记已获授权的站点，提交 `id`、`name`、`origin` 及可选的 `pages`。旧库可沿用既有站点。 |
| `POST /api/seo/v1/tasks` | 提交 `site_id`、`goal` 及可选的 `paths`，并带一个 `Idempotency-Key`。任务类型为 `analysis`，省略路径时使用站点版本中登记的路径。 |
| `GET /api/seo/v1/sites/{site}/tasks/{id}` | 读取站点内的任务、共享状态、模型快照和计划结果。停用的历史关联保留为只读。 |
| `POST /api/seo/v1/sites/{site}/tasks/{id}/control` | 在请求体的 `action` 传入 `pause`、`resume` 或 `cancel`。暂停仍占用同站名额，取消释放名额。 |

Worker 只领取任务受理时关联的计划阶段。计划限定在已登记页面，调用一次模型并校验结构化输出。调用前遇到撤销或不可用的 Profile 时按快照顺序选择备选。调用发出后若结果未知，恢复时记录 `model_delivery_unknown`，避免重复计费。停用试跑时移除开关并重启，已受理任务保留原持久化状态以便重新核对。
