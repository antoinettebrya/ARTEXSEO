# R5-05 集成与发布验收

2026-12-02 验收分支为 `seo-rebuild`。发布对象是 GitHub 分支上的代码。WRT-30 保持 **BLOCKED**，外部 WordPress 实际写入 **0 次**。

## Git 历史

| 阶段 | 经核验的提交 |
| --- | --- |
| R5-01 共享工作流 | `a8f32d059a05da150e87cbed24ba03358acafcf6` |
| R5-02 专业角色合同 | `68edc97f5e96501556b95ebe79cab094ca271848` |
| R5-03 自动编辑及远端基线 | `fda672e8b82b1ed067668eea26402d2e0b77a0c3`、`cf1cf95cb09d24719731592bd31ea8b242e23c00` |
| R5-04 本轮起点 | `403d43c8801bc6f42f56b740dd2c204dd7c8480a` |
| R5-05 验收源码 | `778419dbea75b3035b33dc28aba38271da64d00d` |

开始时，本地 R5-04 是远端 R5-03 的直接后续提交，工作区干净。以上提交按顺序位于同一开发历史。R5-05 保留独立修复及验收文档提交。GitHub 放行以最终推送的精确 SHA 对应的全部 Actions 作业为准。

## 架构及角色

`public.tasks` 和 `seo.tasks.shared_task_id` 关联原 Manager、Engine、Worker 与探索节点租约。站点行锁和活动任务约束保护同站点单活。Master 和 Planner 为同一任务生成受限 DAG。阶段使用冻结的 Profile、Role、路径和预算，结果及来源写入原 PostgreSQL 台账。登记和权限复用原 Agent Registry、Skills Loader、Tools Registry 和按站点批准的只读 MCP。标准模型页、Provider 和用量记录继续提供 Profile 配置与审计。

SEO 产品路由和启动回归覆盖旧任务的只读访问，旧任务不会经历史 API、队列恢复或后台调度重新执行。

| 角色 | 登记与执行 | 本轮证据 |
| --- | --- | --- |
| `seo_master` | 启用，理解目标和汇总 | 共享 DAG、全链路 |
| `seo_goal_analyzer` | 已登记，禁用 | Registry 状态核对 |
| `seo_planner` | 启用，输出和校验工作流计划 | DAG 依赖、失败恢复 |
| `seo_researcher` | 启用，研究已授权页面和归档证据 | 专业角色合同、监控跟进 |
| `seo_keyword_research` | 启用，归档关键词与意图分析 | 证据范围与关键词合同 |
| `seo_technical` | 启用，技术信号及监控 | 页面、Canonical、Robots、站点地图 |
| `seo_content` | 启用，内容简报和编辑 | 新稿、更新、来源、差异 |
| `seo_on_page` | 启用，页面字段建议 | 来源与字段合同 |
| `seo_internal_link` | 启用，内链建议 | 两个站内页面版本证据 |
| `seo_image` | 启用，图片与无障碍简报 | 归档图像证据合同 |
| `seo_wordpress` | 启用，WordPress 证据角色 | 连接和对象证据合同、确定性后端执行 |
| `seo_qa` | 启用，独立审核 | 第一次、第二次不合格及修复上限 |
| `seo_repairer` | 启用，输出新修订 | 两轮修复和修改差异 |
| `seo_final_qa` | 启用，独立终审 | QA 门禁与机器审批 |

共 14 个登记角色，13 个具备启用的执行路径。角色合同与工作流验收组合覆盖这 13 个角色。Writer、Reviewer、Repairer 和 Final QA 分别绑定独立测试 Profile，模型标识为 `model-seo_content`、`model-seo_qa`、`model-seo_repairer` 和 `model-seo_final_qa`。测试响应由隔离夹具提供。用例覆盖冻结、撤销、备用模型独立性、首次审核失败后修复、第二轮失败后再修复，以及达到上限后的 `auto_review_blocked`。

## WordPress、监控及恢复

V1 只读历史和 V2 个人审批链沿用原回归。V3 全链路从写作、修复和终审进入 `AutonomousApproval@1`，创建真实草稿并回读，然后签发 `AutonomousRelease@1`。发布后校对状态、字段指纹、最终 URL、修订 ID 和回执。

已发布普通文章通过原文和修订绑定更新正文，保留原远端对象及已发布状态。隔离测试在远端提交后中断草稿 Worker，随后以同一草稿操作恢复。监控跟进更新模拟响应超时和暂时无法读取回执，再从浏览器对账并核实只有一次 WordPress POST。并发 CAS、签名篡改、过期授权、幂等、人工编辑冲突和条件恢复均由实际 WordPress 验证。专用账号的原生 REST 发布、编辑其他作者文章、删除、插件和主题管理权限检查均被拒绝。

监控保存 HTTP、URL、标题、正文、Canonical、Robots、站点地图、发布状态及独立回读。隔离周期测试覆盖 24 小时暂停与恢复、7 天取消、28 天跟进及重复调度。时间窗及搜索数据用测试归档模拟。跟进任务通过真实共享运行器、独立审核和真实隔离 WordPress 更新。短期波动、缺失和重复日期，以及尚未结束的日期窗均无法单独推动更新。Search Console 日界线按太平洋时区处理。[Search Analytics 日期口径](https://developers.google.com/webmaster-tools/v1/searchanalytics/query)

| 写入计数 | 已提交次数 |
| --- | --- |
| 本地 WordPress Bridge V2 | 11 笔事务，11 个动作 |
| 本地 WordPress Bridge V3 | 2 次草稿，5 次发布、更新或恢复 |
| 本地人工编辑冲突测试 | 2 次原生 REST 编辑 |
| 本地隔离合计 | **20** |
| 外部真实 WordPress | **0** |

本地 20 次由 18 笔 Bridge 事务和 2 次 WordPress 原生 REST 编辑组成。计数取最终隔离套件中实际提交的回执及冲突测试，排除夹具初始化与幂等重放。冲突场景由个人编辑身份调用真实 WordPress 原生 REST 模拟改稿。Worker 故障由隔离传输在远端提交后中断 Worker，配合共享 Worker 重启与 Lease 回归。

## 修改文件

- 监控生产查询 [seo_release_monitor.go](../../db/seo_release_monitor.go)。
- 发布策略与请求 [autonomous-release.tsx](../../web/src/features/seo/autonomous-release.tsx)。
- 共享流程和真实 WordPress 夹具 [seo_autonomous_test.go](../../server/seo_autonomous_test.go)、[seo_release_acceptance_test.go](../../server/seo_release_acceptance_test.go)、[seo_wordpress_release_test.go](../../server/seo_wordpress_release_test.go)。
- 隔离测试与报告 [isolated.sh](../../integrations/wordpress/test/isolated.sh)、[go-results.py](../../integrations/wordpress/test/go-results.py)、[seo-browser.cjs](../../integrations/wordpress/test/seo-browser.cjs)。
- 基线、架构和验收记录 [AGENTS.md](../../AGENTS.md)、[Bridge 标准](07_WORDPRESS_BRIDGE_STANDARD.md)、[实施路线图](11_IMPLEMENTATION_ROADMAP.md) 及本报告。

## 测试证据

| 测试 | PASS | FAIL | SKIPPED |
| --- | ---: | ---: | ---: |
| gofmt、Go build、Go vet | 3 | 0 | 0 |
| Linux Go 全量测试 | 3560 | 0 | 9 |
| Linux Go Race 全量测试 | 3560 | 0 | 9 |
| PostgreSQL 16 迁移及旧数据回归 | 通过 | 0 | 0 |
| WordPress 隔离脚本，含 PHP 和 Schema | 45 | 0 | 0 |
| Chromium 1440px 和 412px，V2 与 R5 | 4 | 0 | 0 |
| TypeScript 和静态生产构建 | 2 | 0 | 0 |
| 前端 Node 测试 | 53 | 0 | 0 |
| Python | 41 | 0 | 0 |
| Shell 功能脚本和 ShellCheck | 通过 | 0 | 0 |
| govulncheck | 通过 | 0 | 0 |
| 自主研究、编辑、审批、发布、回读与跟进 | 通过 | 0 | 0 |

Go 数字按有独立结果的测试和子测试统计。WordPress 专项的跳过项由有夹具的隔离脚本单独运行。其余 7 项包括上游已登记的两项历史测试（issue #9）、两项要求非 root 的对照、一个仅供子进程调用的入口、一个需要真实模型配置的用例，以及需要真实网络命名空间的 iptables 用例。

PostgreSQL 16.16 验收覆盖历史库升级、完整安装、重复执行、站点隔离、共享任务约束、审批和阶段历史、发布回执及监控台账保护、CAS、租约和 fence。R5-05 的 Migration 变更为 0。本次分支推送包含 R5-04 提交已有的 `0034_autonomous_release.sql` 和 `0035_release_monitoring.sql`。验收同时复核 0031–0033 的共享工作流、专业阶段与内容版本。原在线索引脚本在一次性数据库执行了应用与回退。

前端保持原 22 个导航槽位、ID、路径和顺序。真实 Go TLS 后端和 PostgreSQL 供 Chromium 验证任务、Profile 绑定、Agent、DAG、编辑与审核、回执、监控、权限拒绝、网络失败、暂停和恢复。浏览器实际保存了站点监控策略，并通过原模型设置页更新测试角色绑定。桌面使用英文，移动端使用中文。新增浏览器用例复用了原 WordPress CI 作业和真实后端。

隔离镜像使用 WordPress 7.1.5、PHP 8.3.37 和 MariaDB 11.4.13。V1、V2、V3 的 Schema 均按 Draft 2020-12 校验。

GitHub 验收核对同一提交的 `go`、`go-stable`、`govulncheck`、`shell`、`web`、`python`、`wordpress`。 [seo-rebuild 的 CI 记录](https://github.com/antoinettebrya/ARTEXSEO/actions/workflows/ci.yml?query=branch%3Aseo-rebuild)

## 修复、风险与最终状态

- 对账和授权撤销的空载荷在浏览器使用 JSON 请求体，通过原有同源和个人会话检查。
- 无周期配置的发布策略可正常加载、修改并保存。
- 监控仅纳入归档时已经结束的报告窗，每天须有唯一完整的 URL 汇总。
- 隔离验收脚本显式处理身份读取失败并要求新版 Chromium 验收子项产出结果。
- WordPress V3 自动写入范围包括新文章标题、受限 Gutenberg 正文、发布状态和已发布文章正文更新。图片 Alt 与同站链接已有 V2 个人审批隔离证据。V3 的 Alt、内链、SEO 插件 Meta Description、Canonical、Robots 和 Schema 写入仍为建议项。公共 Canonical、Robots 和 Sitemap 属于读回信号。
- 外部 GSC、DataForSEO、第三方 MCP、真实模型组合和长周期生产表现待各自授权验收。索引状态在没有相应证据时保持未知。
- 技术错误、Canonical 偏移、Sitemap 缺失、正文陈旧、意图或排名变化属于监控和研究证据。当前监控自动跟进还要求两段完整、可比较的持续下降数据与匹配的已发布修订。
### 阶段处置

| 阶段 | 结果 |
| --- | --- |
| R5-01 共同运行与编排 | 隔离通过 |
| R5-02 专业 SEO 角色 | 隔离通过 |
| R5-03 多模型合同、修复与机器审批 | 独立测试 Profile 和隔离合同通过 |
| R5-04 自动发布与持续监控 | 隔离 WordPress 通过 |
| R5-05 发布验收 | 本地通过，远端结论核对最终推送的 SHA |
| WRT-30 | **BLOCKED**，等待授权的外部专用站 |

外部 WordPress 写入 **0 次**。外部发布继续受专用站、站点身份及授权门禁保护。
