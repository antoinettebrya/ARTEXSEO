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

## R3 共享注册与模型调用

本轮开发基线为 `ea5351ccfedf515d51818b36d2ca9b52b1a36d3e`。产品启动按原 SEO 迁移账本核对并追加 `0029_shared_registry.sql`。该迁移在 `public.agents` 上区分业务类型，在 `public.mcp_servers` 上加入站点关联与配置修订。已有注册行保留其历史类型和配置，角色 ID 与历史修订继续留档。

SEO 通过 `public.agents`、`agent_skill_visibility`、`public.tools` 和 `agent_visibility` 登记。登记目录含 12 个角色、13 个 Skills 和 3 个只读 Tools。现有执行链只受理 `seo_planner`，其余角色等待各自的执行、模型和验收合同。角色的模型配置和备用策略通过原 LLM Profile 页面绑定。

R2 Worker 用共享任务和阶段 ID 读取已有不可变模型快照及站点路径。Planner 装配经过路径约束的 Skill 和已绑定的 CoreTool，读取受理版本的站点配置以及已授权路径的历史版本引用。每次调用记录在共享用量与 SEO 工具回执。固定范围、预算、超时、租约和模型派发标记继续约束最终调用。

站点 MCP 沿用共享连接器、工具发现缓存和密钥存储。工作空间管理员可登记已授权站点同源的 HTTPS 端点，并发起发现。只缓存与 `seo_read_site_summary` 合同匹配的工具，运行时以已冻结站点和路径组装请求并校验响应。更换端点时重新发现并清除前一端点的凭据。MCP 的远程结果仅提供只读页面状态证据，现有 GSC、DataForSEO 与 WordPress 领域合同沿各自阶段验收。

产品按原试跑开关决定是否接收新 SEO 任务。目录、现有数据读取和站点设置可在试跑关闭时使用。已有个人账户沿用原 Argon2id 凭据、HTTPS 会话和站点成员记录，在 ARTEX 认证中获得本阶段只读权限。反向代理可配置 `ARTEX_SEO_PUBLIC_ORIGIN` 为对外 HTTPS 来源，成员会话和每次站点读取均核对现有授权。

使用 `ea5351c` 二进制建立隔离数据库后，验证了从 28 条已发布迁移升级到 29 条并再次启动。前 28 条迁移校验值一致，历史任务、同名旧 Agent、旧 MCP 和已有管理员会话可继续核对。共享 Worker 回归确认任务恢复后只读取受理前的页面版本和获准的 MCP 摘要，原备用 Profile 继续按快照接续。

## R3 修改文件

- 共享任务与数据库 `agent/assembly.go`、`db/config.go`、`db/seo_accounts.go`、`db/seo_console.go`、`db/seo_migrate.go`、`db/seo_migrations/0029_shared_registry.sql`、`db/seo_registry.go`、`db/seo_sites.go`、`db/seo_tasks.go`
- 服务端与回归 `server/auth.go`、`server/engine.go`、`server/seo_auth.go`、`server/seo_console.go`、`server/seo_mcp.go`、`server/seo_product.go`、`server/seo_registry.go`、`server/seo_registry_test.go`、`server/seo_tasks.go`、`server/seo_tasks_test.go`、`server/seo_worker.go`、`server/server.go`
- SEO Skills `skills/content-brief/SKILL.md`、`skills/content-refresh/SKILL.md`、`skills/content-writing/SKILL.md`、`skills/image-brief/SKILL.md`、`skills/internal-link-analysis/SKILL.md`、`skills/keyword-research/SKILL.md`、`skills/schema-analysis/SKILL.md`、`skills/search-intent-analysis/SKILL.md`、`skills/seo-quality-assurance/SKILL.md`、`skills/seo-task-planning/SKILL.md`、`skills/serp-analysis/SKILL.md`、`skills/technical-seo-audit/SKILL.md`、`skills/wordpress-content-operations/SKILL.md`
- App Shell、页面与前端验收 `web/package.json`、`web/scripts/seo-navigation.test.mjs`、`web/src/app/(auth)/login/page.tsx`、`web/src/app/(main)/layout.tsx`、`web/src/app/(main)/_components/main-content.tsx`、`web/src/app/(main)/_components/sidebar/account-switcher.tsx`、`web/src/app/(main)/_components/sidebar/app-sidebar.tsx`、`web/src/app/(main)/_components/sidebar/nav-main.tsx`、`web/src/app/(main)/_components/sidebar/nav-user.tsx`、`web/src/features/seo/console.tsx`、`web/src/features/seo/records.tsx`、`web/src/features/seo/registry.tsx`、`web/src/features/seo/session.tsx`、`web/src/features/seo/tasks.tsx`、`web/src/i18n/locales/tr.json`、`web/src/i18n/locales/zh-CN.json`、`web/src/lib/auth.ts`、`web/src/navigation/sidebar/sidebar-items.ts`
- 架构记录 `docs/architecture-freeze/03_SEO_REPLACEMENT_MAP.md`、`docs/architecture-freeze/06_RUNTIME_UNIFICATION.md`


## R4-01 WordPress 执行

R3 当前只开放 `seo_planning` 路径。SEO 站点任务仍关联 `public.tasks`，模型快照与现有租约继续由共享运行器维护。R4-01 从已有 `Approval@1` 数据执行经过独立 QA、个人批准和站点授权的操作。WordPress 执行以审批的 `qa_task_id` 绑定站点任务，有共享任务映射的记录在派发前锁定并核验 `public.tasks`。Execution Engine 使用原审批事件、成员会话、CMS 执行租约和 fence。执行结果不明时，由同一域 API 对账。 [WordPress 接口与验证](07_WORDPRESS_BRIDGE_STANDARD.md)

## R5-01 只读工作流

`workflow` 与原 `analysis` 共享站点校验、幂等受理、顶层 `public.tasks` 和队列。追加迁移 `0031_shared_workflow.sql` 保留旧任务映射，记录同一顶层任务的阶段、共享 Intent、依赖、历史尝试、输入输出摘要及角色模型快照。

Master 使用 ARTEX MainAgent 的受限阶段入口理解目标，Planner 使用同一 Agent 会话机制输出严格 JSON 合同。服务端验证角色、路径、预算和依赖以及环路后，在同一事务中登记专业阶段。Research、Keyword、Technical 使用同一个共享 Worker，按当前角色从 Agent Registry 装配技能和工具。Engine 根据依赖领取 Intent，继续使用原心跳、租约和 fence。主控汇总各阶段的可引用结果和证据缺口。

角色工具在模型调用前通过 Shared Assembly 读取并保存证据。站点配置和页面版本限定受理范围及捕获时间。GSC 仅查询已连接属性在获准路径上的历史数据。DataForSEO 仅复用已验证连接与同站记录中可对应这些查询的历史指标。MCP 沿用站点连接、发现结果和角色可见性，仅调用已授权的摘要合同。证据不足时保存缺口。后续阶段接入实时数据链、内容提案及外部执行。

启用沿用 `ARTEX_SEO_SHARED_TASKS=1`。原 LLM Profile 页面绑定 `seo_master`、`seo_planner` 及至少一个支持的专业角色。受理时冻结已绑定角色的原 Profile 修订及备选。模型健康、速率限制和用量记录沿用原设施，阶段账本记录派发版本和冻结费率下的成本。默认任务额度为 120000 Token、20 分钟，每阶段最多 10000 Token、60 秒。单任务使用最多三个已配置的共享 Worker。

暂停和恢复沿用原控制，取消及超时撤销未完成的 Intent。明确失败可重试为新阶段尝试，主控请求重新规划时由操作者发起下一图版本，保留原阶段及已完成的分析。模型派发结果未知时保留未确认状态及预算记录，停止重复发送。只读成员沿用站点查询权限，创建和控制沿用工作空间操作者权限。

任务页 `/function/tasks` 支持提交工作流和分析任务、查看依赖与真实阶段结果、模型用量、证据来源和失败原因。R5-01 的自动化用例留到 R5-05 执行。WRT-30 保持 BLOCKED，外部 WordPress 写入仍需单独授权。

## R5-02 专业 Agent 执行合同

八个专业角色经 ARTEX Agent Registry 和同一个共享 Worker 调度。任务受理时从原 LLM Profile 冻结已绑定角色的快照。Master 和 Planner 从获准角色中选择，Planner 每版最多八个阶段。内链角色需要至少两个获准路径。已生成的 R5-01 专业阶段继续使用其原合同，新生成的专业阶段固定输出合同 v2。阶段重试继承原合同版本。

| 角色 | 只读证据 | v2 产物 |
| --- | --- | --- |
| Research | 页面版本、Search Console 历史记录、已核验连接的同站 SERP 存档 | 研究发现、关注点与下一项检查 |
| Keyword | 对应路径的历史搜索词及经验证的 DataForSEO 指标 | 搜索词、意图评估与服务端附带的实测指标 |
| Technical | 页面记录中的 HTTP、Canonical、Robots 和 JSON-LD 信号，获准 MCP 的 HTTP 摘要 | 具体检查项、严重度、观测与后续验证 |
| Content | 已采集页面和授权搜索记录，可参考前序关键词产物 | 编辑简报、目标读者、目标与提纲 |
| On-page | 页面版本中的 Title、Description 和 H1 | 逐字段建议及相应的原值与页面版本 |
| Internal Link | 两个获准页面的完整捕获版本及已观测出链 | 源路径、目标路径、锚文本和建议位置，排除已记录的出链 |
| Image | 已采集页面及可用图片证据 | 图片用途、位置、宽高比、替代文本和使用权待核项 |
| WordPress | 当前已核验的 Bridge V2 连接修订、站内对象映射和已记录版本 | 连接、映射或版本复核结果。凭据和实时 Connector 不进入阶段 |

模型返回每个角色的固定 JSON 字段。后端校验引用的证据属于当前阶段与路径，并从冻结输入补上版本、已测指标等依据。依赖阶段只接收范围内的结果摘要。证据不足时记录缺口，大记录只截取完整的证据行并标记覆盖情况。任务详情展示专业产物和每条参考来源。

`0032_workflow_specialists.sql` 追加角色和依赖上限，扩展现有阶段和注册记录。历史阶段、Intent 和模型快照继续保留。角色产物是版本化只读建议和简报。正文生成、业务提案与独立 QA 由 R5-03 接入，实时数据和受控 Bridge 执行由 R5-04 接入。WRT-30 继续 BLOCKED。八角色共享工作流、证据隔离、拒绝无依据输出，以及迁移失败回滚和重试用例留到 R5-05 统一运行。

## R5-03 内容生产与机器审批

审查基线为 `57b20d9ca3ca4d291c2f74297aaff521935e6d9d`。R5-01 的共享任务、Intent、租约、配额及冻结 Profile 和 R5-02 的八角色证据合同已联合核对。此范围内未发现需要单独提交的 P0/P1。基线的词典修复提交已通过七项远端 CI。该结果仅对应基线。

站点所有者以有效个人会话在工作区写入版本化策略，按允许路径、动作、语言和额度启动内容工作流。站点锁保护策略变更和任务准入。新文章使用明确登记的目标路径。更新任务固定目标当前完整页面版本。缺少完整覆盖、原文超过输入上限或目标已变化时停止自动放行。策略变更使旧策略下的待执行授权失效。可以单独撤销一张授权。

共享 Engine 在研究 DAG 后登记 Writer、Reviewer、Repairer 和 Final QA 阶段。新增注册角色 `seo_repairer` 和 `seo_final_qa`。所需角色的主备候选从原 ARTEX Profile 冻结。四角色的候选 Profile ID 和规范化模型名称均须互相独立。实际使用的原版本、用量和成本进入现有阶段和模型账本。每次调用前核对当前策略和日额度，已派发但结果未知时保留记录并结束自动链。日额度按 UTC 计算。

内容版本和审核报告共用不可变阶段台账。每次修复增加内容版本及差异，并触发该版本的独立初审。终审接收完整草稿、原文、冻结来源和前一轮问题，独立生成十三维结论。服务端核对每项结论和事实引用，三个修复轮次用尽或终审阻断时保存记录并结束任务。专用工作区展示来源、正文、版本比较、初审和终审结果、修复记录和模型成本。

`0033_autonomous_content.sql` 增加站点策略版本、内容提案索引、机器审批与撤销记录，同时沿用原共享阶段输入输出指纹和历史保护。签发条件绑定内容和来源哈希、当前 Reviewer、Final QA、目标版本、策略、独立模型和预算。批准作为 `AutonomousApproval@1` 保存，签发者类型为 `system_policy`。个人 Approval 生命周期继续走既有入口。

工作区 API 位于 `/api/seo/v1/sites/{site}/autonomous`，提供策略读取和更新、任务创建、提案详情和机器授权撤销。R5-04 的内部边界为 `SEOBridgeTx.VerifyAutonomousApproval`。它按同一站点事务重新核对审批、版本、内容与 QA 指纹、动作、有效期、撤销、策略、Profile 和目标。R5-03 交付给它的是草稿创建或受控正文更新的授权记录。实时 Bridge 预检、CAS、写入和读回属于 R5-04。WRT-30 保持 BLOCKED。
