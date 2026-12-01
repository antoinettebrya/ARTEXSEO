# 08 数据迁移与历史兼容

**现状证据**　数据库核查覆盖原始基线与冻结前开发提交中的 DDL、事务、数据对象、测试与历史验收。生产实例的行数、FK 实际完整性及已应用版本等待已授权的只读对账。生产切换以前先在备份的独立恢复库验证。

## 数据清单

| 需保留的数据 | 实际对象、代码和合同 | 回归位置 | 迁移做法与风险 |
| --- | --- | --- | --- |
| 原 ARTEX 任务、会话、审批和审计 | `db/schema.sql` 的 `public.tasks`、`explorations`、`exploration_nodes`、`main_sessions`、`activity`、`findings`、`intercept_pending`、`task_archives`、`server_logs`。归档的对象存储及文件关系由 `db/task_archives.go` 和原归档层保留 | `db/task_archives_test.go`、`server/auth_epoch_test.go` | 旧数据按原 ID、原事件时间、原主体和归档定位读取。历史审批保留上下文、回执和审计。归档中的路径、对象可达性与访问授权要一并对账。 |
| 旧 SEO 任务与站点 | `internal/seo/migrations/0001_foundation.sql`、`0002_runtime_reliability.sql`、`0003_site_registry.sql`。 `seo.tasks` 的 `(site_id,id)` 被采集、市场、GSC、报告、提案和 QA 引用 | `internal/seo/postgres_test.go` 的 `TestPostgresUpgradeKeepsLegacyState`、`TestPostgresUpgradePreservesExistingSEORecords`、`TestPostgresExpiredLeaseReleasesOnlyInterruptedSite` | 保留原主键、JSONB 记录、站点来源及外键。仅给符合已证明身份与来源的记录添加 Shared Task 映射。已结案或缺少可靠映射的记录按旧路径保留并展示。 |
| 站点数据与 P2 研究 | `seo.site_profile_versions`、`pages/page_versions`、`evidence`、`reports/report_versions`、`gsc_runs/gsc_versions/gsc_rows`、`market_attempts/market_versions`、`optimization_opportunities`，由 `internal/seo/migrations/0003–0011` 及对应 Store 定义 | `internal/seo/gsc_migration_test.go`、`market_upgrade_test.go`、`market_store_test.go` | 保留快照 ID、数据提供方修订、回执、有效窗口、消费额度及证据引用。部分执行状态照原样记录，防止补采或重复扣费。 |
| P2 内容、页面、内链与 QA | `seo.change_proposals`、`body_proposals`、`material_versions`、`page_enhancements`、`link_snapshots` 及各修订、QA 和请求表，迁移 `0012–0016` | `internal/seo/proposal_flow_test.go`、`body_flow_test.go`、`enhancement_upgrade_test.go` | 保留所有提案、修订、输入指纹、原 QA Task 映射与幂等请求。利用站点复合外键验证新运行器输出。 |
| P2/P3 审批身份和执行模拟 | `seo.accounts`、`site_memberships`、`account_sessions`、`approvals`、`approval_actions`、`approval_dependencies`、`approval_events`、`approval_decisions`、决策回执、生命周期和 `approval_executions`，迁移 `0017–0022` | `internal/seo/approval_migration_test.go`、`approval_workflow_test.go`、`approval_simulation_recovery_test.go` | 保留成员资格、原主体、请求人/审批人分离、版本、过期和撤销。映射会话时保持原主体 ID 和权限范围。旧工作空间身份无法映射为个人审批身份。 |
| P3 WP 连接、能力和执行 | `seo.cms_connections`、`cms_capabilities`、`cms_objects`、`cms_object_versions`、`cms_write_pilot`、`cms_executions`、事件、请求、派发、回执，迁移 `0023–0025` | `internal/seo/wordpress_test.go` 的 `TestWordPressMigrationsPreserveSimulation`、`TestWordPressContainer` | 保留站点、远端身份、审批修订、fence 和恢复引用。迁移前对账进行中及未知结果，禁止用新的记录掩盖原执行历史。 |
| 模型、平台、密钥与用量 | `public.llm_profiles/llm_profile_health/task_llm_profiles/llm_usage/llm_records`，`seo.platform_connections` 的 `model`、`gsc`、`dataforseo`，`seo.model_runtime_ids`。核心密钥见 `db/secrets.go`，SEO 加密见 `internal/seo/platform_store.go` | `db/secrets_test.go`、`internal/seo/model_platform_reuse_test.go`、`model_runtime_test.go` | 核对原加密合同、Key 引用和预算、币种、使用量。保留模型修订历史映射与读取能力、数据源行、OAuth 和历史票据。缺失的原模型、主体和价格不补造。 |

## Migration 管理

原 `db/db.go` 的 `Open` 协调 PostgreSQL 初始化和 Migration，`db/migrate.go` 的 `applyMigrations` 使用 `public.schema_migrations`。原版 `db/migrations` 在两个提交内容一致，共 15 个 SQL。开发分支另有 `internal/seo/postgres.go` 的 `Migrate`、`seo.schema_migrations` 和 27 个 SQL。SEO 执行器用事务与 advisory lock，校验发布文件校验和，并拒绝未知或被改写的版本。旧二进制回退若遇到新版本号，须配对恢复数据库。

R2 目标优先使用同一 PostgreSQL 数据库的 `public` 和 `seo` Schema，沿用核心连接和迁移协调，保持原两份迁移历史的读取与校验。兼容过程按现有执行记录走，避免重放已执行的 SQL。当前 `cmd/artex-seo/main.go` 的 `OpenPostgres` 和可选 `ARTEX_SEO_HISTORY_DSN` 证实部署可能分库，跨库 FK 无法生效。若现网分库，先在隔离恢复库证明迁移与同库事务，再由用户确认搬迁。新任务的映射与准入详见 [06 Runtime 统一](06_RUNTIME_UNIFICATION.md)。

## R1.1 公共迁移账本

`main` 与旧 R1/R2 在 `0016`、`0017` 各有自己的 SQL。新版把新装时的 SEO 编号放到 `0025`、`0026`，SQL 内容和 SHA-256 与发布时一致。两套历史回执均以原编号、文件名、校验值和应用时间保留。

| 数据库来源 | 新增回执 | 保留的已应用范围 |
| --- | --- | --- |
| 全新库 | `0001–0015`、`0025–0027` | 公共迁移由当前版本初始化 |
| 已应用旧 R1 | `0026–0027` | 旧 `0016` 作为 `0025` 的执行凭据 |
| 已应用旧 R1、R2 | `0027` | 旧 SEO `0016–0017` 已对应 `0025–0026` |
| 当前 main 的数据库副本 | `0025–0027` | 已核对 `0001–0024` 的身份与校验值 |

启动在原数据库迁移锁下校验回执。未知版本、校验不符、同一编号混入两条历史或缺失历史前缀时停止。隔离 PostgreSQL 16 实际执行了 `9c3e3eb` 的 Schema 和 24 个公开迁移，打开副本后确认保留 24 条、追加 3 条。旧 R1、R2、混合和校验失配路径由仓库迁移测试覆盖。SEO 自有账本及 `0028_shared_task_runtime.sql` 继续按原身份管理。

## 迁移作业的顺序和判定

1. **读取**　用授权的只读连接核对 `public.schema_migrations` 和 `seo.schema_migrations`、列、约束、索引与序列。按站点和状态统计行数，定位缺失 FK、孤儿历史引用、重复活动站点和旧活动租约。检查加密与回执对象可读性，仅记录必要的脱敏标识。
2. **预览**　输出 `旧标识 → 目标关联 → 证据 → 处理状态` 的映射。区分明确可映射、同源已存在、缺证、冲突和保留历史。预览记录审批及执行的版本范围、影响行数和增量边界。R1 模型及 R2 任务先后受各自验收约束。
3. **验证**　在隔离恢复库校验 schema、迁移幂等、升级前后表/站点计数、行级版本和引用、预算账本、历史页面与可复现回执。测试并发建任务、旧租约过期、批准过期、待对账派发和模型撤销。
4. **显式迁移**　记录代码版本、原配置、备份恢复点及可恢复的密钥引用。排空或安全暂停活动任务。同一任务或执行始终只有一个拥有者。应用仅追加的已批准迁移，读取端先验证新旧结构，再切换受控入口。
5. **对账与历史**　以迁移前 ID、站点、修订、审批动作和实际回执为对照。校验活动唯一性、全部已发布 Migration、跨表引用和加密可读样本。保留未映射与历史读接口，发布差异报告。
6. **回退**　遇到外键断裂、授权异常、用量偏差、重复派发、备份恢复失败或核心回归时停止新任务和写入派发，保留升级库和期间增量。切回配套应用、反代配置、密钥引用和已验证的兼容库。对已发出的远端操作先获取回执和独立回读，再按审批做条件撤回。数据库回退与远端对账分别核验。

数据库证据 [原迁移框架](https://github.com/antoinettebrya/ARTEXSEO/blob/e5c7bfcbdd893db26c08f0b004e0169b4ab6ca85/db/migrate.go) · [SEO Migration 校验](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/internal/seo/postgres.go#L39) · [SEO SQL 历史](https://github.com/antoinettebrya/ARTEXSEO/tree/86c605161dce6b2886070d60a905edb3b40d662a/internal/seo/migrations)


## R4-01 WordPress 协议与连接迁移

`0023–0029` 迁移及校验值保持原发布版本。追加 `db/seo_migrations/0030_wordpress_bridge_v2.sql`，使用原有连接、能力和执行表。旧连接成为本站当前连接，使用最早能力验证时间补齐登记时间。新安装身份登记时另建连接 ID，旧连接停用并保留历史引用。旧连接凭据需重新验证，V2 凭据使用 ARTEX 密钥并绑定站点、连接及远端身份。

V1 与 V2 使用原 WordPress 事务回执表。两版命令由契约版本区分，R4 派发使用 `WordPressWrite@2`。历史 `Approval@1`、V1 执行记录及回执沿原表读取，历史未知状态保留供原协议对账。新安装只能接收其登记后获得有效批准的动作。

在 PostgreSQL 16 的历史样本中，验证了迁移失败原子回退、恢复后重复迁移、旧能力、对象版本和 P2 模拟回执可读，以及更换安装身份后的历史关联。回退应用前先确认旧版本可读升级后账本。需要回退数据库时，配对恢复经验证的备份并保留 R4 增量回执；已派发的远端效果独立对账。


## R4-02 审批版本兼容

R4-02 使用现有连接、审批、生命周期和执行账本。历史 V1 回执以及历史批准、撤销和个人决策回执继续走原读取路径。活跃执行授权绑定 `approval_id`、当前版本、当前批准决策、同一决策的个人回执和相同站点的成员版本。撤销后按 `0021` 创建新的审批记录并绑定新一轮 QA。

回归沿用发布的迁移及历史样本，检查升级和回滚、旧连接、历史回执、权限修订及不可变约束。V2、V3、V4 样本在隔离库验证精确版本查询与重新授权，线上生命周期仍按原约束处理。
