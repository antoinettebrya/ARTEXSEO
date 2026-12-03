# R6-04B Elementor 参考适配器

适配器面向 Elementor Core 4.4.2 中已发布的标准 WordPress 文章和页面，文档类型为 `wp-post` 和 `wp-page`。测试从 WordPress.org 下载固定插件包并核对 SHA-256 `e767e637b89254293a219d4a3e3f2db0140e392de18b027df1585cf90c4a3ed5`。 [Elementor 插件目录](https://wordpress.org/plugins/elementor/) · [固定版本原生文档接口](https://plugins.svn.wordpress.org/elementor/tags/4.4.2/core/base/document.php)

## 合同

- `ElementorDocument@1` 绑定 Elementor 版本、文档类型、WordPress 对象 ID、作者、公开 URL 和原生树及文档设置的摘要。对外仅投影经过验证的编辑槽位。公开页面的模板发现证据单独记录。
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

独立 Elementor 夹具为 14 PASS、0 FAIL、0 SKIPPED。真实 HTTPS、受限应用密码和已签名 Bridge 请求贯穿部署及恢复。首次成功响应丢失且原生 CSS 暂时失败后，原回执 GET 自动补齐资源，原生文档保存计数保持为 1。条件恢复后总计 2 次原生文档保存。部署前后均确认该应用密码不能通过常规 WordPress REST 修改已发布页面。生产 WordPress 写入为 0。外部站点和其他 Elementor 版本资格按实际样本站验收。

当前交付覆盖通过原 Bridge 的 Elementor 文档执行、回读及恢复。Elementor 从原 Scheduler 自动发现优化需求、生成结构化提案和通过独立 QA 后启动该适配器的完整工作流，尚未形成端到端验收。共享公共模板另需建立实际引用和影响范围证据。
