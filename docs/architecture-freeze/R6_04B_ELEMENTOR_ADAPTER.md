# R6-04B Elementor 参考适配器

适配器面向 Elementor Core 4.4.2 中已发布的标准 WordPress 文章和页面，文档类型为 `wp-post` 和 `wp-page`。测试从 WordPress.org 下载固定插件包并核对 SHA-256 `e767e637b89254293a219d4a3e3f2db0140e392de18b027df1585cf90c4a3ed5`。 [Elementor 插件目录](https://wordpress.org/plugins/elementor/) · [固定版本原生文档接口](https://plugins.svn.wordpress.org/elementor/tags/4.4.2/core/base/document.php)

## 合同

- `ElementorDocument@1` 绑定 Elementor 版本、文档类型、WordPress 对象 ID、作者、公开 URL 和原生树及文档设置的摘要。对外仅投影经过验证的编辑槽位。公开页面的模板发现证据单独记录。
- 已发布的受管普通文档可以从 Bridge 的 `/wp-json/artexseo/v3/template-deployments/elementor/<id>` 读取编辑槽位。读取要求有效应用密码和 HMAC，绑定站点、当前能力、文档类型、对象 ID 和确切路径。
- 同一路径下的 `/preflight` 对已签名的原始补丁计算 `ElementorDeploymentPlan@1`。计划包含确切对象范围、当前原生摘要、目标原生摘要和原始补丁摘要。预检期间原生保存次数为 0。发布仍需独立 QA、实际预览证据和统一部署许可。
- `ElementorEdits@1` 每次允许最多 24 个槽位编辑。支持标题、受限正文、替换同站已批准图片、修改自定义图注、按钮文本及同站链接，以及容器的四种 flex 方向。
- 动态绑定和全局绑定槽位不可编辑。保留未列入白名单的组件、字段、节点顺序及其原生设置。Elementor Library、Theme Builder 公共模板、Atomic 元素和第三方组件没有独立写入能力。
- 原生预检根据冻结摘要计算目标摘要与补丁摘要。原 Bridge 托管锁、授权和回执时，可调用原生保存函数。适配器在同一个连接上锁定目标及其元数据，复核编辑权限、编辑器锁及 CAS，再通过 Elementor Document 保存。原生保存会重建 WordPress 的内容投影，并失效页面 CSS 和文档缓存。适配器重开原生文档，核对新摘要后才允许调用方提交事务。 [Elementor 保存行为](https://plugins.svn.wordpress.org/elementor/tags/4.4.2/core/base/document.php) · [保存后的 WordPress 钩子](https://developers.elementor.com/docs/hooks/save-editor-data.html)
- 配置 `ARTEXSEO_BRIDGE_ELEMENTOR_DEPLOYMENTS=true` 后，原 Bridge 仍核对已授权范围、确切 Elementor 版本、站点和文档。签名回调只为这次操作把原生编辑检查映射到已批准的单一对象，回调退出后立即撤下映射。条件恢复使用原回执保存的逆向槽位值，绑定原操作、原对象及两端摘要。
- 部署事务单独提交待完成的 CSS 资源状态。原操作 GET 可以在当前文档仍匹配已提交摘要时，通过 Elementor 原生方法重新生成和核验 CSS。资源就绪前保留已提交回执与待处理原因，恢复资源期间不再次保存文档。
- 第三方钩子改变受保护原生数据时，事务回滚并失效相应对象缓存。任意第三方外部副作用的事务语义尚无验收证据。

## 隔离验收

在已有 Chromium 和 Playwright 依赖的环境运行：

```bash
bash integrations/wordpress/test/elementor-isolated.sh
```

测试在 WordPress 7.1.5、PHP 8.3.37、MariaDB 11.4.13 和 Elementor 4.4.2 中用原生编辑器 API 创建样本。Chromium 先验证原页面并预热 CSS。随后一次提交七个槽位的变化，验证公开正文、媒体及 Alt、按钮和计算样式，再登录 WordPress 原生后台重开编辑器，验证 Elementor 当前文档、预览 iframe 和保留组件。条件恢复重新得到初始原生摘要，Chromium 再次验证编辑器和公开页面。夹具还覆盖过期来源、外站链接、保护槽位，以及原生钩子改变保护数据时的事务回滚。

独立 Elementor 夹具为 17 PASS、0 FAIL、0 SKIPPED。真实 HTTPS、受限应用密码和已签名 Bridge 请求贯穿部署及恢复。签名原生读取拒绝错配路径，应用密码不足以读取已授权的编辑槽位。签名预检拒绝过期来源，并以零次原生保存算出后续发布使用的目标。首次成功响应丢失且原生 CSS 暂时失败后，原回执 GET 自动补齐资源，原生文档保存计数保持为 1。条件恢复后总计 2 次 Bridge 原生文档保存。部署前后均确认该应用密码不能通过常规 WordPress REST 修改已发布页面。生产 WordPress 写入为 0。外部站点和其他 Elementor 版本资格按实际样本站验收。

原 Scheduler 可为已授权的普通 Elementor 文档创建共享候选任务。该任务使用原模型池生成结构化提案，经过独立审核、签名预检、同一候选的隔离预览和视觉 QA，再由机器授权派发给原 Bridge。独立适配器验收和共享工作流端到端验收分别记录。

共享 Runtime 隔离验收使用两个独立 WordPress 安装。预览站真实保存候选并重开原生编辑器，录得 1440px 和 412px 画面。独立视觉模型夹具收到对应的两张归档 WebP。共享任务向目标站发送一次签名预检和一次签名部署。预检原生保存为零，部署后原生保存为一次。实际公开正文摘要匹配隔离预览，且两个尺寸渲染和已发布文档的原生编辑器再次通过。原归档字节与摘要保持冻结，读取 PostgreSQL JSONB 后比较链接、正文和附件 ID 的原生类型和值。普通 Elementor 文档的适配器验收继续在常规 WordPress CI 运行，双站共享任务验收另行进行。

## R6-04B.1 自动恢复

恢复补丁只包含原 WordPress 对象 ID、对象类型、文档类型和精确路径。恢复命令验证原部署回执和两个版本，绑定新操作与原操作。Bridge 在原生对象锁内从原回执读取逆向槽位数据，按已部署版本执行 CAS。公开回读核对实际改动的槽位和独立读取的原生版本。

派发记录区分本地未发送、Bridge 明确拒绝、已发送后的响应丢失和无法确认发送情况。无回执时继续按原操作查询。超过原命令有效期后，只有通过同一操作锁读取日志并签名的 Bridge 才能证明操作未执行。超时、通用 404 和旧 Bridge 缺少证明时继续记录未知结果。

常规 WordPress CI 保留独立适配器测试，覆盖拒绝过期版本、签名未执行证明、资源补齐与原生恢复。使用项目 Go、Docker、Node、Playwright 与 Chromium，单独运行可重现的共享 Runtime 双站验收。

```bash
bash integrations/wordpress/test/elementor-runtime.sh
```

入口创建独立目标站与预览站，使用当前环境的测试 PostgreSQL 或启动固定版本的测试容器。Scheduler 自动准入，实际隔离预览由独立视觉夹具核对。目标站在签名部署后返回公开 HTTP 500，触发生产恢复入口。恢复成功响应和首次回执查询被故意丢弃，随后按原恢复操作对账并确认原生摘要、公开内容和编辑器。隔离目标站预检原生保存为 0，部署和恢复分别保存一次。真实外部供应方调用和外部 WordPress 写入均为 0。

## 共享库来源

Elementor Core 4.4.2 的库插入流程将元素复制到目标文档。已授权站点的 PHP 集成也可以直接调用 Elementor 提供的公开渲染接口，在多个页面实时嵌入同一个库文档。原匿名签名探测只在 Elementor 渲染该库对象并将其原生文档标记输出到当前公开响应时，记录 `elementor_library` 的对象 ID、版本摘要和 `observe_only` 能力。 [Core 库读取与复制](https://plugins.svn.wordpress.org/elementor/tags/4.4.2/includes/template-library/sources/local.php) · [Core 原生渲染接口](https://plugins.svn.wordpress.org/elementor/tags/4.4.2/includes/frontend.php)

隔离站的两个实际嵌入页追踪到同一原生来源，且随隔离管理员调用 Elementor 原生保存和恢复一起变化。原生导入产生的副本保留原内容，渲染结果被丢弃的路径也未出现活跃来源。共享库对象的 Bridge 签名写入被拒绝。对给定 URL 的实际来源观察无法枚举任意主题、插件、动态条件和缓存下的完整影响范围。Pro Template Widget 和 Atomic 共享组件的写入资格仍待实样验收。 [Pro Template Widget](https://elementor.com/help/template-widget-pro/) · [共享组件权限](https://elementor.com/help/components-2/)
