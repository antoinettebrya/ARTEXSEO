# R6-04A 搜索证据和主题增长

## 配置

在原同步页选择站点。站点所有者可配置 Google Search Console property 与 OAuth 刷新凭据，配置 DataForSEO 的账户、语言、地区、设备、关键词和种子，或启用站内公开页面采集。启用后原 Scheduler 建立首次同步任务。开启周期同步后按各数据源间隔继续运行，已批准的大目录按任务范围轮转。手动补采通过同一个共享阶段，单次可指定最多 62 个日历日的 Search Console 历史窗口。

站点配置的凭据由现有密钥封装加密。保存后显示待验证，成功请求后才显示证据状态。同步页分开展示实际覆盖、缺失或未定稿、空结果、已归档成功版本与失败原因。已知供应方费用记录为整数微美元，未知费用保持空值。

Search Console 的 OAuth 客户端 ID、密钥和刷新令牌应来自同一客户端。通过 Google OAuth Playground 取令牌时，先选择使用自己的 OAuth 凭据，并在同一个客户端下验证令牌可刷新，再保存配置。同步状态分别显示 OAuth 刷新请求和 Search Console 资源权限的错误。令牌端点的诊断记录使用经过校验的固定错误分类和 HTTP 状态。 [Google OAuth Playground](https://developers.google.com/oauthplayground/)

在原发布策略中选定固定 WordPress permalink 和创建规则，并在插件本地配置同一允许范围。示例 permalink 为 `/guides/%postname%/`，创建规则为 `{"prefix":"/guides/","slug_prefix":"guide"}`。保留已有 `ARTEXSEO_BRIDGE_RELEASE_PATHS` 精确范围。新增本地配置如下。

```php
define('ARTEXSEO_BRIDGE_CREATE_RULES', [
    ['prefix' => '/guides/', 'slug_prefix' => 'guide'],
]);
```

WordPress 保持实际 permalink 设置。旧精确范围仍用于原有更新和恢复。创建目录只授权经签名的单个新文章目标。修改创建能力后按原 WRT-30 资格流程核验能力指纹。

在原主题策略中配置站点业务、种子、语言、市场、准入目录、每日配额、积压上限和必要证据，并明确开启自动发现与自动准入。研究与独立题审使用原模型 Profile 和角色。没有 GSC 历史的站点可按配置使用市场和页面证据。更新建议保留为主题候选，已有文章更新仍使用独立发布策略。

## 运行与恢复

- 旧归档和旧任务输入保留原来的时间截止。新任务的 `search_sync` 在主控、研究或监控之前执行，成功后保存不可变的版本 ID 集合。同一任务内的 Agent 从这些 ID 读取证据。新市场数据保持真实的站点或主题归属，GSC 查询与路径的关联来自归档的查询行。
- GSC URL 总量与报告查询分别分页。监控使用实际可比较的完整七日 URL 总量，缺失日期不补零。已配置 GSC 的发布后监控等候定稿窗口。证据尚未齐全时追加后续观察。同步和监控共享一个站点任务，等待和恢复由原任务租约负责。
- DataForSEO 覆盖关键词指标、Google 自然 SERP 和 Keyword Suggestions。HTTP 与任务状态分别判断。相同范围的有效数据直接复用。付费请求在发送前记入台账，响应不明保留原尝试及费用状态。AI 的费用模式和 unknown 选项不参与市场调用。
- 主题 QA 独立记录覆盖风险。主题准入在站点锁内复核版本、证据、长期授权、冲突和配额，保存唯一主题与路径，再创建原内容工作流。没有交互会话的 Scheduler 也使用这条内部入口。
- Bridge 通过签名的只读路径检查报告已占用的路径。机器许可绑定精确路径和主题准入 ID。已有草稿、保留 Slug 和发布冲突由 Bridge 再核验。已提交而响应丢失时继续按原 operation ID 对账，媒体和正文继续执行原有 CAS 与独立回读。

## 验收入口

定向回归为 `go test -race ./internal/searchsync`、`go test -race ./db ./server` 中的搜索同步、主题和图像用例，以及 `bash integrations/wordpress/test/isolated.sh`。前端继续使用工作流、导航与静态构建检查。真实供应方资格验收与本轮隔离结果分开，生产 Bridge 继续沿用 WRT-30。
