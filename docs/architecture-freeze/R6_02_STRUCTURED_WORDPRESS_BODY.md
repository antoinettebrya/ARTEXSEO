# R6-02 WordPress 结构化正文与固定目录

开发基线为 R6-01.1 的 `ba452692119de92b45fe747d1796f92b8eaf5fed`，对应的七个 CI 作业已通过。WRT-30 保持 **BLOCKED**，验证和写入均在隔离环境进行。 [R6-01.1 GitHub CI](https://github.com/antoinettebrya/ARTEXSEO/actions/runs/46872204153)

## 正文合同与历史保留

原写作、修复、独立 QA、机器批准和发布阶段继续由同一个 ARTEX 任务运行器执行。`WordPressBody@1` 复用 V3 签名载荷及原审批、Fence、对象修订和前后字段摘要，并增加当前原始 `post_content` 的 SHA-256。该合同用于包含受保护块的已发布文章更新及对应条件恢复。

正文编译按原顺序定位已有的纯文本段落、H2、H3。结构化采集给模型提供同样的编辑位置。获准文本替换维持块类型、级别和顺序。原有 Gutenberg 列表、图片和分隔线连同它们之间的空白逐字节保留。写入前核对冻结采集和独立公网渲染。WordPress 端在原事务和对象锁内调用核心块词法分析，核对源摘要和每个保留范围，拒绝拆除受保护块、改图片 Alt、移动块或使用旧正文摘要。新草稿和原纯文本发布合同维持现有行为。

公网观察记录 `body_template` 和比较规则。支持原 `entry-content`、`wp-block-post-content`、同一 `article` 内的 `post-content` 以及 `itemprop="articleBody"`。明确嵌套的标记定位到最内层正文，独立并存的正文标记报告未知。结构化观察比对块顺序、列表结构和文字、链接目标、图片地址、Alt、图注及分隔线。WordPress 核心排版沿用 R6-01.1，既有纯文本摘要和历史回执仍可读取。 [R6-01.1 规则](R6_01_1_RENDERING_AND_DAILY_QUOTA.md)

## 固定目录路径

允许配置形如 `/guides/how-to/%postname%/` 的 WordPress 普通文章固定链接。每次操作仍须命中站点路径、站点发布策略及 Bridge 精确白名单。签名、Slug 保留检查、对象 CAS 和独立读回使用同一个获准目录路径。空段、点路径、编码分隔符、查询串和片段均拒绝。`0038_release_directory_paths.sql` 追加数据库路径约束，原历史迁移和已登记路径继续可用。 [WordPress `get_permalink()`](https://developer.wordpress.org/reference/functions/get_permalink/)

## 验收范围

隔离 WordPress 的新用例使用两级目录完成草稿、发布、结构化更新和条件恢复。测试主题用真实 `articleBody` 包装正文。同一对象的独立 REST 读回、公开页比较和新修订核对受保护字节。改列表、改 Alt、删除受保护块或省略正文契约的请求全部被拒绝，无成功回执。生成的结构化请求由 Draft 2020-12 Schema 验证。纯文本发布、R6-01.1 自动补采、Browser 和旧接口用例继续执行。

当前范围覆盖固定文字目录、已知静态 Gutenberg 块、可明确定位的模板和现有编辑合同能够表达的段落及标题布局。动态分类或日期固定链接、短代码、插件动态块和自定义模板需要单独验证。生产仍依赖专用站 WRT-30 和独立放行。 [seo-rebuild CI](https://github.com/antoinettebrya/ARTEXSEO/actions/workflows/ci.yml?query=branch%3Aseo-rebuild)
