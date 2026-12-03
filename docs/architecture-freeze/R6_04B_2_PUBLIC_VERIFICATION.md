# R6-04B.2 公开验证、恢复与效果观察

审查基线为 `a7628f1b230ec1fd8964f19822e69e14e7e8b4e3`。本阶段复用 Scheduler、共享 Site Task、Intent 租约、冻结模型和站点策略、单一 WordPress Bridge 及原发布账本。

## 候选与公开样式

隔离预览根据候选实际改动提取样式验证目标。包括受支持的 Classic 源码样式、区块容器属性和 Elementor 布局槽位。目标包含节点定位、属性或计算样式。与候选摘要、对象版本和影响路由一并冻结。两个视口分别保存所需的 1440px 和 412px 浏览器证据。

原生对象版本与公开渲染分别核对。公开投影关注批准的标题、链接、图片、部件、索引信号和样式，保留受支持的动态来源投影。需要计算样式的候选必须在两个视口证明批准结果。Elementor 样式验证使用实际页面引用的受控同源 URL，保留其版本查询。页面 HTTP 200、CSS 文本声明或未带版本的资源均不足以关闭回读。

## 派发与条件恢复

- 原结果未知时，使用原 operation ID 查询签名回执。成功回执与独立回读分别记账。
- 原生模板每个协调阶段向 PostgreSQL 追加一次公开核验观测。短期可读不匹配维持等待状态，临时读取失败单独记录。连续三次可读不匹配且首尾至少相隔二十秒时进入条件恢复判断。
- 条件恢复以确认的父操作、原始对象及源版本为依据。发送前重验授权、策略和目标版本。对象漂移记录冲突，未知恢复使用原恢复操作核对。恢复后分别核验原生对象与冻结的原始公开证据。
- Classic 和原生新恢复的已验证回执与两个 dispatch 终态在同一个租约事务中提交。Classic 旧流程留下的部分终态会根据已验证的原操作、载荷和源目标摘要补齐。补齐在访问远端工作进程之前完成，重复协调只读取现有证据。

## 页面效果观察

搜索表现驱动的已验证更新冻结 GSC property、比较窗口、统计依据、发布操作和发布后对象版本。调度通过窗口与统计依据判断能否重新评价。归档 ID 变化和正文版本更新不会单独触发重复改写。观察期仍可按独立正文问题准入。回滚、对象身份和策略变化留存单独事件。页面界面显示等待有效统计窗口的状态。 [页面运营与数据边界](R6_04B_PAGE_OPERATIONS.md)

## 隔离验收入口

`0056_seo_page_search_observations.sql` 追加搜索观察及终态历史。`0057_seo_native_template_readback.sql` 追加原生发布的公开核验观测。Classic 恢复终态复用现有发布和派发账本。

- `bash integrations/wordpress/test/isolated.sh` 运行真实 WordPress、PostgreSQL 和 Chromium 回归，含 Classic 与 Block 原共享运行器。
- `bash integrations/wordpress/test/elementor-runtime.sh` 启动独立预览站和发布站，验证共享 Scheduler、模型夹具、审核、真实浏览器预览、原生发布、恢复和回读。现有 WordPress CI 作业检查 `TestSEOElementorSharedRecovery` 的 Go JSON 结果。缺失和跳过使必跑验收失败。
- GSC、写作和视觉请求使用受控测试夹具。生产 WordPress 与真实供应方资格继续按项目试点条件单独记录。

| 回归 | 主要断言 |
| --- | --- |
| `TestWordPressTemplateResponsivePublicProof` | 旧容器类名、旧样式、旧版本 CSS、仅移动视口仍旧均无法通过。两个视口显示批准样式后通过。 |
| `TestWordPressNativeBlockSharedRuntime`、`TestSEOElementorSharedRecovery` | 短期缓存只执行一次发布。持续不匹配发起一次条件恢复。恢复响应丢失后核对原操作。并发修改与撤权分别停止恢复写入。 |
| `TestWordPressR604ManagedWorkflow/GSCObservationGatesSearchOnly` | 首次搜索更新后，两轮旧窗口检查及同窗口重新归档均保留原准入、Writer 调用和写入计数。独立标题修复与新完整窗口各产生一次受控写入。 |
| `TestSEOTemplateFileRestoreSettlesBothDispatches` | 失效租约被回收后补齐旧部分终态。两个 dispatch 均为 `restored`，重复补齐不增加发送或事件。 |

当前范围覆盖已可识别的 Classic 单主题 PHP/CSS、Block 模板和受管 Elementor 文档。动态生成且无法静态定位的样式、无法唯一定位的选择器及未适配的构建器公共模板仍需对应适配。

R6-04C 使用已签名目录生成多对象候选，继续采用既有调度与独立审核。不可变影响范围与有界预览批次的设计见 [R6-04C](R6_04C_DESIGN.md)。
