# 11 分阶段实施路线图

| 阶段 | 入口与出件 | 放行证据 | 失败后的处理 |
| --- | --- | --- | --- |
| **AF · Architecture Freeze** | 核实两端提交，静态阅读核心、SEO、P3-01、Migration 和测试。交付 12 份规划文档 | 文件映射、依赖图、兼容与回退、18 项验收索引完整。现有实现、历史验证与未验证内容均有出处 | 对缺少证据的条目标记待核对。用户确认后才进入 R1 |
| **R1 · LLM Unification** | 复用 `db/config.go`、`server/server_mgmt.go`、`agent/provider.go`、`llmpool`。迁移 `seo.platform_connections(kind='model')` 的配置引用和 `Role` 绑定，固定配置与撤销 | Profile 配置唯一，原协议、目录、隐藏密钥、RPS/RPM、回退、用量和历史回归。SEO 同用例核对快照、紧急撤销和价格。 [05 模型统一](05_LLM_UNIFICATION.md) | 停止新模型分流，按任务版本对账，恢复配套应用、配置和数据库。数据源类型保留 |
| **R1.1 · 共享核心安全与迁移兼容** | 核对 main 的 208 个提交，适配共享安全修复，保留两条 Migration 历史。锁定快照写入和凭据路由。 [审计记录](R1_1_MAIN_AUDIT.md) | 隔离 PostgreSQL、Go Race 和前端 CI。按历史真实模型回执重放可验证配置及角色绑定。 [模型证据](R1_1_MODEL_MIGRATION_RECORD.md) | 使用迁移前数据库和配套应用回退，保留升级期间的追加记录以供对账 |
| **R2 · Runtime Unification** | 接入 `server.Engine`、`Manager.CreateTaskWithOptions`、原主控/规划/Worker，建立 `seo.tasks` → `public.tasks` 的映射。先隔离试跑只读 SEO 合同 | 同站并发、排队和锁、暂停、重启、跨站拒绝、旧请求幂等、预算与角色范围验收。P2/P3 的关系和只读历史一致。 [06 Runtime 统一](06_RUNTIME_UNIFICATION.md) | 暂停统一入口，按所有者和 claim token 对账，恢复原拥有者到可恢复任务。保持旧业务执行关闭 |
| **R3 · SEO Registry Integration** | 通过原 `loadSkillsConfined`、`SetToolResolve`、MCP 发现接 SEO。认证业务类型，完成旧业务注册、导航和可运行 API 退出 | 22 项槽位、路径权限、启动/恢复和历史导入测试。确认目录和调用都只有允许的 SEO 项。通过后才开放 R2 的新生产任务入口。 [02 退出](02_PENTEST_REMOVAL.md) · [03 替换矩阵](03_SEO_REPLACEMENT_MAP.md) | 关闭受影响路由或分派，切回已隔离的 SEO 发布，恢复历史读取与日志 |
| **R4 · WordPress Bridge Standardization** | 以 P3-01 现有 Connector、审批版本、CAS、回读为出发点，版本化对接 WP-001 | 隔离环境重验 WRT-01～29，批准的真实专用站完成 WRT-30。验证权限、逐动作绑定、编辑者并发、未知结果、条件撤回。 [07 Bridge 标准](07_WORDPRESS_BRIDGE_STANDARD.md) | 停止外部写派发，查远端回执及独立读回。按适用版本逐项对账，满足批准后再撤回 |
| **R5 · SEO Full Workflow** | 用同一顶层 Task 承载目标、计划、专业 Agent、独立 QA、审批、执行和监控。保留领域证据链 | 一站一任务端到端，静态站/GSC/DataForSEO 或可用 CMS 数据按权限选用。断言预算、任务版本、R4 写入资格与读回 | 退回已验证的阶段接线，保留版本和审批记录。写入停发并按回执对账 |
| **R6 · Production Operations** | 多站调度、预算、暂停恢复、错误告警和容量。测量成功请求、延迟、错误率、模型与数据源额度、数据库和 Worker 资源 | 与对应业务基线比较，验证集中资源边界与可操作回退。并发、池或新增组件以测得的需求和瓶颈为依据 | 降低已确定的并发、暂停受影响站点或切回上个已验收阶段，保护活动任务及远端回执 |

## 顺序和交接

R1 先完成模型来源与固定合同，R2 才接统一运行。R3 的可执行资源和任务准入验收是统一生产入口的放行条件。R4 完成后才在 R5 使用新 Bridge 写入能力。跨批次的映射、Schema 变更、回退版本和操作授权分别由对应实施阶段确认。

阶段验收应提交源码、现有及新增测试、版本/对象、运行结果和失败回退证据。以 [09 风险矩阵](09_DEPENDENCY_AND_RISK_MATRIX.md) 和 [12 验收规则](12_ARCHITECTURE_VALIDATION.md) 作为交接依据。


## R3、R4-01 与 R4-02

R3 的共享注册、Planner 路径和 22 个导航槽位已在 `3674ec2` 验收。R4-01 接入 WordPress Bridge V2、连接管理、个人审批、条件写入、独立回读、对账和条件撤回。多个独立安装分站登记，写入只在明确配置的隔离单站试点开放。外部试点 WRT-30 等待专用站和授权，正式生产开关保持关闭。 [连接、协议与测试](07_WORDPRESS_BRIDGE_STANDARD.md)


R4-02 收敛 V1 为只读历史接口，执行授权绑定当前个人批准版本。GitHub Actions 的 `wordpress` 作业自动运行固定环境下的 WordPress、PostgreSQL 和 Chromium 验收。P3-01 原测试和 R4-01 本地测试保留为各自阶段证据。外部专用站验收 WRT-30 继续等待授权。 [Bridge 协议和验收入口](07_WORDPRESS_BRIDGE_STANDARD.md)

## R5 全系统集成

R5-01 接入共享任务和 DAG，R5-02 接入专业 Agent 和证据合同，R5-03 接入独立 QA、自动修复与机器审批，R5-04 接入机器发布授权、WordPress Bridge V3、站点额度和发布监控。 [R5-04 调用链](R5_04_AUTONOMOUS_RELEASE.md)

R5-05 完成 Go、Race、PostgreSQL、WordPress 和双尺寸 Chromium 的本地隔离验收。共享工作流能从研究与编辑运行到发布、回读及下一次优化。分支发布结果以验收提交的七项 GitHub Actions 为准。WRT-30 保持 **BLOCKED**，生产站点开通依赖专用站验收和独立授权。 [R5-05 验收记录](R5_05_ACCEPTANCE.md)

R6-01 将发布结果对账、草稿续接、监控补采和条件恢复额度接入现有调度器。WordPress 生产放行仍依赖 WRT-30 专用站和独立授权。 [R6-01 恢复与发布完整性](R6_01_RECOVERY_AND_RELEASE_INTEGRITY.md)

R6-01.1 兼容 WordPress 核心排版规则，将重规划候选的提案额度等待与传输错误退避分开，并在证据过期后追加只读观察版本。 [R6-01.1 排版与每日额度](R6_01_1_RENDERING_AND_DAILY_QUOTA.md)

R6-02 接续实现已发布文章的结构化正文更新，保留存量列表、图片和分隔线，并支持固定目录与可识别正文模板。 [R6-02 结构化正文](R6_02_STRUCTURED_WORDPRESS_BODY.md)

R6-04B 分批交付页面目录与准入、实际模板来源、受管 PHP 和区块主题发布，以及 Elementor 普通文档适配。公共构建器模板的观察范围与写入资格分别记录。 [页面运营](R6_04B_PAGE_OPERATIONS.md) · [模板来源及区块部署](R6_04B_TEMPLATE_SOURCES.md) · [主题工作流](R6_04B_CLASSIC_AUTOMATION.md) · [Elementor 参考适配](R6_04B_ELEMENTOR_ADAPTER.md)

R6-04B.1 补齐自动优化的原问题验证、主题派发与恢复协调，以及结构化公开回读。R6-04B.2 收尾候选样式验证、持久化原生模板恢复和 GSC 效果观察。R6-04C 继续沿用目录驱动的多目标准入和分批验证设计。 [R6-04B.1 恢复合同](R6_04B_1_RECOVERY.md) · [R6-04B.2 公开验证](R6_04B_2_PUBLIC_VERIFICATION.md) · [R6-04C 设计](R6_04C_DESIGN.md)

R6-04C.1 补齐 Block 前台故障恢复，并将目录对象、冻结影响清单和现有规模内的自动发布接入原 Scheduler。R6-04C.2 处理大影响范围的跨批预览、公开读回和恢复。 [R6-04C.1 目录模板运营](R6_04C_1_DIRECTORY_OPERATIONS.md)
