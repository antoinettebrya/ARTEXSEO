# R6-01.1 WordPress 排版与每日额度等待

开发基线为 `e9a5f8a03b2154c43cefaefd4b89654772aa58ef`。验收使用隔离 WordPress、PostgreSQL、Redis 和 Chromium。WRT-30 保持 **BLOCKED**，外部 WordPress 写入为 **0 次**。

## 公网正文规则

新观察用 `body_comparison: wordpress-texturize-v1` 记录比较规则。识别唯一正文容器后，优先比较原有的有序段落和 H2/H3 摘要。纯文本 V3 正文也可与根据批准源文推导的 WordPress 排版结果匹配。转换在 HTML 实体解码前应用于文本片段。

| 原文 | 允许的核心渲染 |
| --- | --- |
| `...` | `…` |
| `---` 或有空白边界的 `--` | `—` |
| 其他 `--` 或有空白边界的 `-` | `–`。`xn--` 域名保留 |
| `12x34` 等符合核心规则的数字组合 | `12×34`。保留数字、字母单词和 `0x12` 形式 |
| 带前置空格的 `(tm)` | `™` |

V3 写作端把普通引号与撇号存成 HTML 实体，正文仍按 HTML 解码后的同一字符核对。适用范围为使用这些核心排版规则的站点和输出原文的渲染配置。自定义插件的文字改写、特殊排版和未知正文结构仍待验证。批准摘要、原始 WordPress 字段、远端修订、历史公网摘要和 CAS 维持原合同。 [WordPress `wptexturize()`](https://developer.wordpress.org/reference/functions/wptexturize/)

## 额度与重新观察

达到每日提案额度时，PostgreSQL 在同一查询内返回额度对应的下一 UTC 午夜。Scheduler 在原监控准入台账追加 `daily_quota`，在重置时间前跳过该候选。额度等待不消耗普通故障的重试次数。已到期等待会再次经过原站点锁、策略、连接和任务检查。

观察有效期为 48 小时。到期后，Scheduler 只能创建原监控阶段的只读复查，追加新的观察版本。源站对象漂移、连接变化、撤销或取消仍阻止后续重规划。复查要获得相对旧记录更新的搜索数据并重新确认持续下降，才允许重规划。同一发布操作使用原有幂等键及唯一约束产生至多一个重规划任务。每次写入继续绑定独立审批、当前对象版本和原 Bridge 执行约束。

`0037_release_monitor_quota.sql` 保留原监控观察、准入和重规划关系，将已有记录关联到第 1 版观察。它为旧的最后一条每日额度等待追加一条按原 UTC 日重置的记录。保留过期的旧观察与补采后的新观察。 [R6-01 历史验收](R6_01_RECOVERY_AND_RELEASE_INTEGRITY.md)

## 验收方式

- `TestWordPressPublicBodyTypography` 对照真实字符变化、原样输出和不受支持的原文结构。旧缓存、空正文和未知模板继续由既有测试覆盖。
- `TestWordPressR504` 用 `en_US` 和 `de_DE` 核心翻译的真实 HTTP 渲染验证正文。共享任务验证正常发布直接进入监控，以及旧缓存、版本漂移和 POST 幂等。
- 隔离测试用当前日耗尽的提案额度核对 UTC 重置时间，追加已到期的等待并提供恢复的额度，验证实际 Scheduler 自动续接。同一操作只创建一个重规划任务。过期和取消用例独立核对补采及写入次数。

隔离验收检出原正文在两个核心语言配置下的 `Wait…`、`12×34`、`1990–1999` 和破折号。第 11 次额度等待仍登记准确的 UTC 午夜。复查保留两版观察，缺少更新搜索证据时没有写入。跨日续接使用隔离台账模拟已到期的重置。 [GitHub 对应提交验收](https://github.com/antoinettebrya/ARTEXSEO/actions/workflows/ci.yml?query=branch%3Aseo-rebuild)
