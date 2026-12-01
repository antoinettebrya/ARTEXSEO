# 05 大模型管理统一方案

**决定**　原 ARTEX LLM Profile 成为唯一可编辑模型配置来源。SEO 角色消费可验证的 Profile 引用、冻结版本和预算。R1 已获确认并在 `seo-rebuild` 开始。

## R1 已接入的入口

在原「系统 › 大模型」页面创建或编辑 LLM Profile，再到「SEO 模型绑定」按角色选择首选和有序备用 Profile。配置、目录、测试和凭据由原 Profile 入口管理。SEO 绑定只保存引用。Profile 修订、SEO 绑定和撤销字段使用 `0025`。旧 R1 数据库继续按原 `0016` 回执识别这组字段。 [迁移与数据兼容](08_DATA_MIGRATION_AND_COMPATIBILITY.md)

| 接口 | 用途 |
| --- | --- |
| `GET /api/seo/v1/model-bindings` | 查看绑定、原 Profile 当前修订和可用状态。在同一个库恢复了 `seo.agents` 时，这里也列出旧角色版本和模型参考。 |
| `PUT /api/seo/v1/model-bindings/{role}` | 写入 `primary_profile_id`、`backup_profile_ids` 和预期 `revision`。Profile ID 使用字符串。首建 revision 为 0。显式关联旧角色时传入 `legacy_role_revision`，由后端核对角色修订和已有的 Provider、模型。 |
| `POST /api/seo/v1/model-bindings/{role}/snapshot` | 接收 `task_tokens`、`stage_tokens`、`max_output_tokens`、`timeout_seconds`，返回已固定的 Profile 候选及其参数、价格、限速、重试和预算。密钥与代理凭据仅存在加密 Profile 修订中。 |
| `POST /api/llm/profiles/{id}/seo-revoke` | 停用该 Profile 的全部 SEO 修订。以后生成的快照只在仍可用的已绑定 Profile 中选取。撤销后可用原入口新建 Profile 并重新绑定。 |

普通 Profile 编辑把配置和价格放在同一事务提交。已固定的修订仍可解析到原配置。Profile 删除或 SEO 紧急撤销会阻止解析该 Profile 的历史修订。快照中的候选顺序由角色绑定明确指定，预算与价格版本随快照返回。

旧任务、平台连接和历史审批仍保存在原数据中。旧模型迁移通过原 Profile 入口配置，经预览后显式绑定。现有迁移接口将角色与 Profile 引用关联，旧凭据的实际转配和生产数据对账属于部署验收。R2 在 Shared Task 受理时持久化该快照，并在每次模型出站前调用 `ResolveSEOProfile` 复核撤销状态。

## 本地验收

- 隔离 PostgreSQL 16 验证全新安装和原 15 个 Migration 升级，覆盖配置和价格一起提交、失败回滚、并发冻结、撤销和备用顺序。
- 用冻结版本的 27 个 SEO Migration 与测试数据演练升级。旧角色、模型及 GSC/DataForSEO 样本和迁移账本前后一致。自动化回归另覆盖旧任务快照和预算未被重写。
- 新路由使用原会话鉴权。Go 竞态测试覆盖新绑定和原 Profile、密文、任务队列与 Model Pool 回归。前端通过 Biome、国际化、TypeScript 和 32 页静态构建。

## 冻结时的现状核验

| 能力 | 原 ARTEX | 冻结前 SEO 实现 | 数据及测试 | R1 目标与风险 |
| --- | --- | --- | --- | --- |
| 配置管理、目录、启用和选择 | `server/server.go` 注册 `GET/POST /api/llm/profiles`。`server/server_mgmt.go` 的 `pgSaveProfile`、`pgListModels`（`POST /api/llm/models`）、`pgActivateProfile` 调用 `db/config.go` 的 `SaveProfile`、`ProfileByID` 等方法 | `internal/seo/platform_http.go` 仍维护 `/api/seo/v1/model-connections` 的编辑、测试、目录和恢复。`web/src/components/seo-model-connections.tsx` 仍是 SEO 编辑入口 | `public.llm_profiles`，`seo.platform_connections(kind='model')`。 `server/llm_models_ssrf_test.go`、`internal/seo/model_platform_reuse_test.go` | 原页面和 API 管理 Profile。SEO 的模型管理路径成为同一服务的入口或只读兼容投影。避免配置 API 看似统一、后台仍双写。 |
| 协议、密钥、Base URL、代理、请求头、推理和输出参数 | `agent/provider.go` 的 Provider 构造和 `db/config.go` 的 `LLMProfile`。原 Profile 支持 OpenAI Chat、Responses、Anthropic、Ollama、Bedrock Gateway，并有流式、上下文、代理、请求头、限速和重试设置 | `agent/provider.go` 使用 `llmconnect.BaseURL` 与 `SDKConfig`。SEO `NormaRunner` 用 `llmconnect.Normalize`、`ListModels`、`NewProvider`，当前三种非流式协议。两侧密文来源不同 | `db/secrets.go` 与 `internal/seo/platform_store.go` 各负责现有加密格式。`llmconnect/provider_test.go`、`agent/provider_env_test.go`、`internal/seo/model_probe_test.go` | 保留原功能。SEO 双模式探测和安全出站接在共享服务上。协议不支持参数时显式返回，原会话头、流式、私有网关能力逐项做回归。原 `LLMProfile` 缺少 SEO 可配置的 `request_timeout_seconds`。迁移须承接该字段或等价的有界策略，保留原调用默认行为。 |
| 主备、限速、健康和恢复 | `server/llmpool.go` 的 `poolChain`、`poolForBinding` 和 `llmpool.Pool`/`Registry`。`server/task_llm.go` 的原任务链动态解析 | `internal/seo/model_runtime.go` 和 `platform_models.go` 仍有自己的候选排序、选择与阶段尝试，健康复用 `llmpool.Registry`，SEO 修订分配单独的运行 ID | `public.llm_profile_health`、`public.task_llm_profiles`、`seo.model_runtime_ids`。`llmpool/pool_test.go`、`server/task_llm_rotation_test.go`、`internal/seo/model_runtime_test.go` | Shared Pool 使用已固定候选，原调用仍支持原路由。统一冷却和术语，验证重启、同修订并发限速、备用选择、输出后停止和取消。 |
| 快照、用量、价格和预算 | 原 `public.task_llm_profiles` 记录任务链并有 `llm_chain_revision`，`db/llm_usage.go` 管用量及成本 | `freezeRole`/`freezePool` 把已配置的连接修订和候选冻结进 `Task.RoleConfigs`。 `pinnedProvider` 读取该修订的密文，阶段预算在 `engine.go` 与 `model_runtime.go` 结算 | `public.llm_usage`、`public.llm_records`、`seo.tasks.record`、`seo.platform_connections`。`server/task_llm_usage_test.go`、`internal/seo/model_runtime_test.go` | 增加原 Profile 的不可变执行修订和凭据撤销能力。保持估算、实际、未知分栏，重试与用量去重。SEO 的单进程健康和限速语义记录为现状，跨进程约束在实际部署需要时验证。原任务链的修订代表成员/路由变化，仍需独立保存配置版本。 |

证据 [原 Profile 定义](https://github.com/antoinettebrya/ARTEXSEO/blob/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85/db/schema.sql#L370) · [现有 SEO 固定候选](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/internal/seo/platform_models.go#L275) · [历史 LLM-REUSE 验收](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/LLM_REUSE_VALIDATION.md)

## R1 快照合同

共享 Profile 层提供两个读取语义。配置管理读取当前版本。任务执行使用指定版本，并在取得密钥或实际出站前检查撤销状态。这里的版本存储结构属于 R1 扩展，AF 现有 Schema 中尚未具备这一合同。

| 快照字段 | 含义与使用规则 |
| --- | --- |
| `profile_id`、`profile_revision`、`provider`、`model_id`、`parameter_version` | 创建任务时由服务端解析。编辑当前 Profile、切换默认、调整优先级不改变已受理任务 |
| 允许的主备 Profile 修订、模型选择策略、限速策略 | 保存完整有序候选及其范围。共享池每次只在此集合中选择。切换受剩余阶段预算和已观测输出约束 |
| `price_version`、币种、预算合同 | 固定任务、阶段和调用预算、请求超时、重试上限。使用现有角色授权入口和站点归属。原 EUR/百万 Token 和 SEO USD/EUR 微单位按字段语义转换，保留原值与版本 |
| 凭据引用及撤销状态 | 快照只含引用。密钥、代理鉴权和自定义 Header 的敏感值留在原秘密存储。紧急撤销独立于普通编辑，已缓存 Provider、重试和排队恢复都须复核 |
| 请求结果及审计 | 保存真实请求模型、可获得的实际模型、参数版本、用量、错误类别、最终原因和安全请求 ID。实际列、估算列和未知值各自保留 |

SEO Agent 配置仅绑定首选、备选允许列表与优先级，保留角色输出上限、Token、阶段、超时、重试、Tool 权限与 QA 模型。服务端出站上限取 Profile、角色、上下文和剩余任务/阶段预算中的有效限制。预算预留与结算使用已有用量语义，同一逻辑调用的回执按稳定标识去重。

## 迁移与失败处理

1. **预览**　依据 `kind/id/revision` 盘点旧模型修订、当前角色使用和运行中任务，查看现有原 Profile。对可证明同一 Provider、模型、参数和授权的记录建立旧 UUID＋修订到原整数 ID＋修订的映射。待匹配、密文不可解、协议不支持和价格不确定项留待处置。
2. **共享能力补齐**　沿用 `SaveProfile`、原 Provider、Model Pool、退避和秘密存储扩展版本解析。转换密文时由其原存储解密并在共享存储重新封装。目录、通信探测、Agent 探测依旧分别验证。
3. **可控迁移**　只迁移经过验证的模型配置，切换角色绑定的读取。GSC/DataForSEO 在 `seo.platform_connections` 的数据源行与 OAuth 合同保留。旧 `model` 行只作为历史任务和证据的读取来源，逐步停用其写接口。SEO 环境变量旧配置保留必要的历史兼容，新 SEO 任务遇到未绑定有效 Profile 时应明确拒绝受理。
4. **分流与回退**　在同一任务快照上只给一个 Profile 解析器执行权。新任务先在隔离环境确认切换，活跃旧任务按原快照处理或安全暂停。遇到失配、密钥不可读、用量重复或越权出站时停止对新任务使用新版入口，按 [08 数据兼容](08_DATA_MIGRATION_AND_COMPATIBILITY.md) 恢复配对的应用与数据库，保全搬迁后的增量。
5. **验收**　沿用现有 `model_platform_reuse_test.go`、`model_probe_test.go`、`model_runtime_test.go`、`llmpool/pool_test.go`。补原 Profile 编辑不影响已受理任务、紧急撤销阻止所有未出站尝试、候选无法越界、未知价格不虚构，以及普通保存与重启后的合约。已有 LLM-R14 仅证明一次 OpenAI Chat 网关路径，Responses、Anthropic、Ollama、Bedrock 各自按支持范围验证。

冻结前的 `pinnedProvider` 读取的是固定修订，停用更新版本仍可访问旧快照。R1 需要单独的凭据撤销门补足紧急失效语义。此项及跨进程限速能力以新测试和真实样本验收为准。

## R1.1 快照和凭据保护

- `0027` 将 `public.llm_profile_versions` 设为仅追加。PostgreSQL 拒绝更新、删除和清空，保留 Profile 删除前的已接收修订。解析历史修订仍需验证当前 Profile 存在且已授权。快照密钥轮换需要另行验证既有密文的重新封装和恢复。
- 保存 Profile 时，数据库锁定当前行并比较协议、标准化 API 根路径和代理。原路由的空密钥编辑保留密钥，变更路由时须随请求提交该路由的凭据。跨路由的 Bedrock 自定义请求头按新配置保存。
- 连接测试和模型目录共用出站地址校验。模型客户端仅跟随同源跳转。已存 Profile 的空 Base URL 使用协议默认端点，进程的默认 Base URL 环境变量用于显式的环境配置入口。
- 既有实际网关回执、隔离库参数和角色绑定重放的结果见 [LLM-R14 模型迁移证据](R1_1_MODEL_MIGRATION_RECORD.md)。共享安全变更见 [main 差异审计](R1_1_MAIN_AUDIT.md)。
