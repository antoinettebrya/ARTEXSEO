# R6-04C.1 目录驱动模板运营

审查基线为 `b0bdd2cd14a8fecb641722792ab08568259d4e5c`。模板发现、候选生成、独立审核、隔离预览、发布与恢复继续使用原 Scheduler、共享 Site Task、Intent 租约、模型池和单一 WordPress Bridge。

## Block 前台渲染故障恢复

收到已绑定原发布命令的签名回执后，使用原 Block 来源端点的签名后置条件读取核验当前对象。读取绑定精确主题、模板类型、逻辑标识、原生对象 ID、内容摘要和版本。它在 WordPress 原生对象与存储层核验版本，前台 PHP 渲染、区块输出及缺失的探测钩子不再阻断这一步。

签名路由关联和公开页面继续参与正常发布与恢复后的验证。前台和签名路由探测都返回 500 时，只有原生对象仍匹配发布回执，且同一路径独立观察到渲染错误，才累计有界恢复判据。原生读取暂不可用时继续等待。版本变化进入冲突，恢复发送仍执行当前授权与 Bridge CAS。响应未知时查询原恢复 ID。

旧 Bridge 继续使用原有签名路由读取合同。站点要具备前台探测同时失效时的恢复能力，需要部署本阶段 Bridge 的签名后置条件读取支持。

`TestWordPressNativeBlockSharedRuntime` 必跑 `render_500_lost_restore` 和 `render_500_conflict`。前者在同一次发布后令公开页面与签名探测实际返回 500，保留可读的原生 REST 与回执，再丢弃恢复响应与首次回执读取。后者在同样故障期间执行独立修改，验证原生版本冲突停止恢复。两个场景使用固定 WordPress、PostgreSQL 与 Chromium 夹具。

## Bridge 目录授权

受信任站点可通过 `ARTEXSEO_BRIDGE_BLOCK_TEMPLATE_DIRECTORY` 授权当前主题中的 `wp_template`、`wp_template_part` 或两者。配置包含确切 `theme`、允许的 `kinds` 与布尔值 `create_override`。原精确规则优先，包括拒绝创建数据库覆盖。格式错误的精确规则阻止目录授权。目录配置进入同一 Bridge 能力指纹，继续要求原部署权限、各次签名命令中的确切原生对象及版本检查。

Elementor 普通文档复用现有受管对象类型和同站路径前缀规则。Classic 使用原主题工作进程已授权的主题、文件和路由。
