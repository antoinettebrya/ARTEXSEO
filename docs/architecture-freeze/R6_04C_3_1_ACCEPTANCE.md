# R6-04C.3.1 Classic 发布准入与 Worker 观察

审查基线为 `6098b10ae4d7e6953167715c3b89089422b79937`。实现继续使用原 Scheduler、Site Task、Intent、独立机器 QA、主题 Worker、Bridge 和恢复账本。

## Classic 分批发布的原始证据

预览归档中的候选、影响清单、来源、路由和双视口证据共同约束发布。Classic 分批发布从相同归档提取每条路由的原始渲染、正文、索引及样式观察。授权端重新读取当前候选的归档，核对整组观察和签名覆盖，再保存发布记录。条件恢复使用原始观察和原操作的源版本验证全部路由。

历史单批合同使用原有的 `original_public` 摘要。已持久化的分批记录可以继续使用 `original_observed`。仅保存旧摘要的分批记录需要从同一候选的归档重建完整观察，并核对历史摘要及样式证明。历史发布记录与操作身份保持原样。

## 远程节点观察

新 Worker 在同一个代际锁中读取并验证当前版本、原操作回执或已证实的缺失，以及 Worker 时钟。中心通过已绑定站点和安装的 mTLS 通道核对原 operation ID 和包摘要，再按同一读证判定发布、恢复、等待或冲突。

旧 Worker 保留原读取通道。当两次读取可能跨越本次操作的正常提交边界时，中心继续查询原操作。活动任务先前记录的节点冲突只能由已认证的同操作证据纠正。旧审计事件和已关闭任务的历史终态继续保留。

## 验收入口

精确 SHA 的常规 CI 执行七项作业，包括全量 Go Race 和原隔离 WordPress 测试。独立扩展工作流分开运行 Classic 25 路由，以及 `257_whole_scope`、`257_last_preview_blocked`、`512_later_public_mismatch`。每个作业检查精确 SHA 和对应的 Go 测试结果。未运行或跳过任何必需场景都会使作业失败。 Classic 扩展验收使用隔离试点授权窗口及独立测试时限，保留实际调度退避。

本机需要提供独立 PostgreSQL、Docker 和 Playwright。在仓库根目录，使用 `ARTEX_WP_FIXTURE_MODE=classic-batches bash integrations/wordpress/test/isolated.sh` 运行 Classic。使用 `ARTEX_WP_FIXTURE_MODE=large-template ARTEX_WP_LARGE_TEMPLATE_SCENARIO=257_whole_scope bash integrations/wordpress/test/isolated.sh` 运行指定规模场景。日志记录影响路由、批次、双视口覆盖、发送与落盘对账，以及发布和恢复回读。

验收分为数据库与合同测试、真实隔离 Runtime 测试、真实模型供应方测试和真实外部站点试点。扩展作业使用真实 WordPress、PostgreSQL 和 Chromium，模型生成及视觉审核由隔离夹具提供。真实模型供应方和外部独立 VPS 继续依照项目试点授权单独验收。
