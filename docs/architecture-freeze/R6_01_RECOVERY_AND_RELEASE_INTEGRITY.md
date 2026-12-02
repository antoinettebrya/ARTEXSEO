# R6-01 无人值守恢复与 WordPress 发布完整性

开发基线为 `8c522f941de28ea5c5e7e75416e565d8b6026e8c`，包含 R5-05 源码 `778419dbea75b3035b33dc28aba38271da64d00d`。验收使用一次性 PostgreSQL、WordPress 与 Redis。WRT-30 保持 **BLOCKED**，外部 WordPress 写入 **0 次**。

## 原任务的恢复路径

写作、审核、修复和终审继续绑定独立的既有 ARTEX Profile，机器批准由确定性后端检查。Scheduler 从持久化记录发现到期阶段，同一 Manager 和 Engine 在原 `public.tasks`、`seo.tasks.shared_task_id` 下运行新的确定性 Intent。Worker 继续使用 Lease 和 Fence。每次等待追加新阶段版本，原阶段输出、模型快照、审批、发布及观察证据留在原台账中。每个恢复阶段最多五次尝试，四个间隔为 5、20、60、180 秒，受原任务期限和暂停状态约束。

| 证据或状态 | 后续处理 |
| --- | --- |
| 已预留，R6 的发送证据缺失 | 只有持有效原任务租约的 Worker 可以按当前授权使用相同 ID 和原始载荷。若原授权已失效或任务结束，记录已确认未执行 |
| 已提交发送证据 | PostgreSQL 同步提交发生在 POST 前。发送窗口、实际 claim 摘要、操作 ID 和载荷均可审计。进程在此之后退出视为送达未知 |
| 执行结果未知 | 用相同 ID 读取回执。缺失回执继续保留未知并按退避重读，原 POST 次数不增加 |
| 回执确认，等待回读 | 继续检查 WordPress 提交后处理、独立对象与修订。发布及更新还要校对公网正文 |
| 已验证 | 已确认草稿续接原任务的发布步骤。已验证的发布、更新和正文恢复进入监控 |
| 冲突、拒绝、撤销、恢复停止或耗尽 | 停止不满足授权或完整性条件的写入。保留审批、历史回执和可用的只读诊断 |

续接为独立的受控写入。它重新核对任务、站点和路径、Policy 与个人站点所有者、机器审批及模型撤销、Bridge 安装 UUID 和连接修订、正文及对象版本、当日预算、Pilot 与短时签名有效期。现有人工 reconcile 路由仍用于只读诊断。升级前已有的终态任务保留历史，旧 `dispatch` 行没有 R6 发送证据并继续视为送达未知，可按原 ID 诊断。

## 发布事务与提交后处理

Bridge 3.1 在同一个 InnoDB 事务中提交获准的内容、CAS 所绑定的修订、默认分类关系、幂等回执与提交后处理记录。后处理清理文章、修订、计数及分类缓存，按核心分类规则重算计数。状态转换、保存及保存后钩子发生在内容事务提交后。显式创建的受控修订由核心修订检查保留。Bridge 能力摘要更新，执行端现有 Pilot 在独立授权下核对新版摘要。

正常请求先尝试处理既有后处理记录。若在提交后中断，WordPress 原生分钟级 WP-Cron 重新读取这个记录。部署采用外部调度调用 WP-Cron 时，该钩子须包含在正常 WordPress 调度内。恢复可重复执行核心缓存清理和分类重算。第三方保存钩子在执行前持久化开始标记并按原操作去重。若钩子批次中途终止，后续只修复核心缓存与计数，并报告钩子结果不确定。对钩子产生的额外正文编辑以独立读回检出并阻止继续执行。 [WordPress 状态转换](https://developer.wordpress.org/reference/functions/wp_transition_post_status/) · [WordPress 保存与后置钩子](https://developer.wordpress.org/reference/functions/wp_insert_post/)

公网回读在同站点批准路径上独立请求 HTML，只对唯一可识别的 `entry-content` 或 `wp-block-post-content` 正文区取有序段落、H2、H3，解码 HTML、归一空白并比对正文摘要。HTTP 200 仍可能是旧缓存。未知布局、正文不一致、空正文和传输错误各自留下证据，只有匹配才标为发布已验证。条件恢复要求两次可识别的正文为空、同一对象和原修订 CAS，并按原更新回执恢复批准前的正文。

隔离验证的组合为 WordPress 7.1.5、PHP 8.3、MariaDB 11.4、Yoast SEO 28.9、Redis Object Cache 3.0.2 与 Redis 7.4.7。夹具用生命周期观察插件记录核心钩子，并在本地打开 Yoast indexable 计算。验收仅覆盖此组合的专用账号、默认分类、持久化对象缓存及可观察生命周期。第三方任意钩子、页面缓存网关、其他主题以及 SEO 插件字段的写入未做生产验证。自动写入字段沿用 V3。 [Yoast SEO](https://wordpress.org/plugins/wordpress-seo/) · [Redis Object Cache](https://wordpress.org/plugins/redis-cache/)

## 监控调度与恢复额度

监控传输失败或正文暂不可验证时保留阶段快照，按同一 Intent 机制补采，最终观察追加到原监控台账。识别到对象漂移、连接身份变化或站点权限不适用时结束该次观察。搜索数据尚未就绪时记录状态，禁止由缺失或单窗数据推动自动重写。候选准入失败按原因追加停止或有上限的退避记录，固定 12 条的扫描会跳过已退避或已结束候选。

启用条件恢复的正文更新会在同一站点事务内预留当前 UTC 日的一笔总操作及一笔更新额度。实际恢复原子消耗这笔预留。完成且无需恢复、取消或终态失败都会结算，超时记为到期。预留最长 15 分钟且截止于当天 UTC 午夜，跨日不会带入或增加额度。即使额度足够，后续写入仍须通过当前策略、安全和对象校验。

## 修改与迁移范围

- `db/seo_migrations/0036_release_recovery.sql` 追加发送证据、阶段恢复时间、恢复额度及监控准入历史。数据库升级保持 0001–0035 的历史内容。
- `db/seo_release*.go`、`db/seo_tasks.go`、`db/seo_workflow*.go` 和 `server/seo_release*.go`、`server/scheduler.go` 接通原运行器、发布和监控。
- `internal/wordpress/release*.go`、`integrations/wordpress/artexseo-bridge` 加入提交后回执语义和独立公网正文比较。原 V3 写入 Schema 继续使用。
- `web/src/features/seo` 和现有词典展示恢复次数、时间、原因及出版状态。原 22 个导航槽位验收继续执行。
- 现有 WordPress 和浏览器夹具覆盖真实发布和恢复。现有 `web` CI 增加 `npm run test:seo-workflow`。

## 验收证据

隔离测试在发送前打断 Worker 并取得新 claim，在 WordPress 已提交后丢弃响应，暂停原任务并用同一 PostgreSQL 重建 Manager 与 Engine。先注入回执与对象读取故障，再返回此前捕获的真实旧 HTML。最终同一更新 ID 的 WordPress POST 只有一次。草稿恢复后可续接发布，撤销机器批准后只读回原草稿。测试另外覆盖并发 CAS、旧请求重放、历史台账保护和人工编辑冲突。

最后周期的测试将既定 28 天间隔推进到到期点。前 12 条不能准入的隔离候选留下了终止原因，下一批的真实发布对象通过补采完成监控。条件恢复用例将日总操作和日更新额度推到上限，恢复只消耗原子预留。公网旧内容、WordPress 提交到后处理之间的阻塞以及暂时连接故障由夹具注入。

| 本地测试 | PASS | FAIL | SKIPPED |
| --- | ---: | ---: | ---: |
| Linux Go 全量 | 3566 | 0 | 9 |
| Linux Race 全量 | 3566 | 0 | 9 |
| WordPress 隔离套件，含 PHP 和 V1–V3 Schema | 65 | 0 | 0 |
| Chromium，包括两种尺寸的等待状态和完成状态 | 6 | 0 | 0 |
| 前端 Node，包括 `test:seo-workflow` 和导航 | 53 | 0 | 0 |
| Python | 41 | 0 | 0 |

隔离 PostgreSQL 历史库升级、Go build 和 vet、TypeScript、静态导出、Shell 及依赖漏洞检查均已通过。普通 Go 和 Race 的数字包含子项，WordPress 夹具在独立套件运行。其余跳过为上游历史用例、测试用户或系统权限条件，以及要求外部模型配置的测试。

最终本地隔离套件的内容写入为 23 次。WordPress 台账中有 11 笔 V2 事务、3 次 V3 草稿和 7 次 V3 发布、更新或恢复。另有 2 次用于冲突测试的原生 WordPress 编辑。夹具初始化、同 ID 幂等重放和缓存补处理单独处理，外部 WordPress 内容写入 0 次。

GitHub 验收核对最终提交对应的七个 CI 作业。 [seo-rebuild 的 CI 记录](https://github.com/antoinettebrya/ARTEXSEO/actions/workflows/ci.yml?query=branch%3Aseo-rebuild)

真实外部模型、搜索数据提供方和生产站点留待独立授权的验证。后续生产放行先完成 WRT-30，同时核对专用站的计时、WP-Cron、支持的插件组合及内容模板。
