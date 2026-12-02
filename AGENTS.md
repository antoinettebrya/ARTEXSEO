# ARTEXSEO — 最新开发基线与长期执行规则

## 一、项目仓库与唯一开发基线

GitHub 仓库：

[https://github.com/antoinettebrya/ARTEXSEO](https://github.com/antoinettebrya/ARTEXSEO)

开发分支：

`seo-rebuild`

**当前最新审查基线：**

以通过全部所需 CI 作业并完成核对的最新 `origin/seo-rebuild` HEAD 为准。

R5-05 的已验收远端提交为 `8c522f941de28ea5c5e7e75416e565d8b6026e8c`，源码提交为 `778419dbea75b3035b33dc28aba38271da64d00d`。后续开发仍须核对最新远端 HEAD 的历史与 CI。 [R5-05 验收记录](docs/architecture-freeze/R5_05_ACCEPTANCE.md) · [R6-01 恢复验收](docs/architecture-freeze/R6_01_RECOVERY_AND_RELEASE_INTEGRITY.md)

前序提交：

- R5-04 WordPress Bridge V3 发布与持续监控：`403d43c8801bc6f42f56b740dd2c204dd7c8480a`
- R5-03 集成测试修复：`cf1cf95cb09d24719731592bd31ea8b242e23c00`
- R5-03 持续内容生产、独立 QA 与机器审批：`fda672e8b82b1ed067668eea26402d2e0b77a0c3`
- R5-02 词典修复：`57b20d9ca3ca4d291c2f74297aaff521935e6d9d`
- R5-02 专业 Agent 执行合同：`68edc97f5e96501556b95ebe79cab094ca271848`
- R5-01 共享工作流：`a8f32d059a05da150e87cbed24ba03358acafcf6`
- R4-03 WordPress 外部试点准备与父子审批回归：`9fc09cdbbb1210c0ed463d26374d1262b83463fe`
- R4-02 Bridge 安全闭环与集成 CI：`8f4f1b4a3ced78776c697c39f3f2e04292c8c3b6`（R4-03 的直接父提交）
- R4-01 WordPress Bridge：`5e245bdec58101c2dfb48c48d4fa2a86cfc57957`（R4-02 的直接父提交）
- R2：`95eaedea9e1b382c8f144dea46c7c1eebc8c6ab6`
- R1.1：`b6f9a230491e4e6524c5fc48abf83d9ff9730e93`

R1.1 包含 R2 和 R1.1 两个原始提交的完整变更。

从现在开始，所有新开发、修复、重构、测试和架构扩展，必须基于包含 R5-05 源码 `778419db` 的最新已核验远端提交。

禁止重新使用：

- `main@e5c7bfcb` 作为开发基线。
- `seo-autopilot-v1@86c6051` 作为开发基线。
- R2 `95eaede` 作为最新基线。
- 任何旧版架构文档替代最新实现。

旧提交仅用于历史兼容性审计和代码溯源。

## 二、每次开发开始前必须执行

1. 获取 GitHub 最新远端信息。
2. 确认当前分支为 `seo-rebuild`。
3. 检查本地工作区是否存在未提交修改。
4. 核对本地 HEAD 与远端 HEAD。
5. 确认 R5-05 源码 `778419db` 及上次已验收的远端 HEAD 都在当前提交历史中。
6. 检查基线之后是否已有其他开发提交。
7. 阅读相关 AGENTS.md、架构文档、接口定义、数据库迁移和测试。

如果远端 HEAD 已经超过上次验收的 SHA，必须先审查新增提交，将经过核验的最新 HEAD 更新为后续基线。

如果发现分支分叉、历史被改写、未提交文件或不明变更，不得擅自覆盖、重置或强制同步，先报告并等待确认。

## 三、三个不可改变的架构决定

### 1. Protect：保护 ARTEX 原核心

必须保留并优先复用：

- ARTEX Agent Runtime
- MainAgent / Planner / Worker
- Task Runtime
- Agent Registry
- Skills Registry / Loader
- Tools Catalog / Registry
- MCP 连接、发现和调用
- LLM Profile / Provider / Model Pool
- 用户认证、权限和审计
- PostgreSQL、Migration 和原有基础设施
- 原 ARTEX UI、App Shell 和布局风格

禁止为了 SEO 功能重复开发上述通用能力。

### 2. Remove：彻底退出渗透测试业务

渗透测试、漏洞扫描、攻击类 Agent 和相关业务不再属于产品功能。

必须确保：

- 不再注册可执行的渗透业务 Agent。
- 不再向 SEO Agent 暴露渗透业务 Skills。
- 不再向 SEO Agent 暴露渗透业务 Tools。
- 不再允许旧渗透业务任务创建和自动恢复。
- 不再允许通过旧 API、后台调度和历史任务恢复入口重新执行。
- 历史数据保留，只允许经过授权的只读查询。
- 不能仅仅隐藏菜单来代替真正的业务退出。

注意：不得因此删除 ARTEX 的通用 Runtime、工具执行框架、安全防护、MCP 和其他可复用基础设施。

### 3. Unify：统一大模型管理

原 ARTEX LLM Profile 是唯一模型配置来源。

必须复用：

- 原模型管理页面。
- 原 Profile 管理 API。
- 原 Provider。
- 原模型目录和连接测试。
- 原密钥存储。
- 原 Model Pool。
- 原限速、健康检查和备用模型机制。
- 原模型用量与成本记录。

SEO 角色只能绑定原 Profile，不得另外创建一套独立的供应商配置管理系统。

必须保留已完成的模型版本冻结、历史快照、预算约束和紧急撤销机制。

## 四、SEO 系统目标架构

ARTEXSEO 是建立在 ARTEX 核心之上的专业 SEO 业务体系。

核心原则：

**一个网站 = 一个独立 Site Task。**

用户输入网站和自然语言优化目标后，由 ARTEX 统一 Runtime 负责任务生命周期，SEO 专业 Agent 负责领域工作。

目标工作链：

1. 接收 SEO 目标。
2. MasterAgent 理解需求。
3. Planner 制定执行计划。
4. 动态选择专业 SEO Agent。
5. 通过统一 Skills、Tools 和 MCP 获取能力。
6. 调用 GSC、DataForSEO、WordPress Bridge 等业务适配器。
7. 保存研究资料、数据证据和版本。
8. 生成优化方案和内容提案。
9. Independent QA 独立审核。
10. 根据审批权限执行。
11. 通过 WordPress Bridge 写入授权网站。
12. 独立回读验证执行结果。
13. 持续监控和优化。

所有 Agent 必须继承同一任务的：

- site_id
- task_id
- 用户权限
- 站点授权
- 模型配置快照
- Token 预算
- 执行时间限制
- 审计记录

禁止 Agent 擅自扩大站点范围或绕过审批。

## 五、WordPress 统一连接标准

ARTEXSEO Bridge 是所有 WordPress 站点的标准连接组件。

不得为不同 WordPress 网站重复开发不同的连接架构。

统一使用：

- 站点身份认证。
- HTTPS 通信。
- 能力发现。
- 页面和内容读取。
- 页面版本管理。
- 内容提案。
- 审批授权。
- 受控写入。
- 幂等执行。
- 独立回读。
- 执行审计。
- 失败恢复。

保留 P3-01 已有的审批、CAS、fence、回执和受控写入合同。

未经明确授权，不得直接修改生产站点内容。

## 六、数据库与历史兼容规则

以下约束永久有效：

1. 不得修改已发布 Migration。
2. 新数据库结构只能通过追加 Migration 实现。
3. 保留原 `public.tasks`。
4. 保留 `seo.tasks` 和 `site_id`。
5. 保留 `shared_task_id` 关联。
6. 保留任务租约、执行记录和审计。
7. 保留旧 SEO 数据、审批、报告、证据和版本。
8. 不得为了简化架构删除历史数据。
9. 不得绕过原有数据迁移校验。
10. 不得在未经验证的情况下执行生产数据库迁移。

所有数据结构修改必须提供升级、兼容、恢复和回归测试。

## 七、开发实施规则

每个开发阶段必须遵循：

**第一步：源码审计**

先检查现有实现，确认是否已有可以复用的功能。

**第二步：架构核对**

明确本次涉及的模块、调用链、数据库、接口和依赖。

**第三步：变更范围**

明确：

- 哪些文件可以修改。
- 哪些文件不能修改。
- 哪些功能需要复用。
- 哪些旧实现需要退出。
- 哪些数据库结构需要追加。

**第四步：实施**

必须在 `seo-rebuild` 分支上开发。

不得修改 `main`，不得擅自合并其他分支，不得重写历史提交。

**第五步：自动化测试**

根据变更范围执行：

- Go build
- Go vet
- Go test
- Go race
- PostgreSQL Migration 测试
- 前端 TypeScript
- 前端构建
- 相关业务回归
- 多站点隔离测试
- 权限与安全测试

不得把没有执行的测试标记为通过。

**第六步：提交与验收**

**主动推送是本项目的长期交付规则。** 每个独立开发阶段完成后，应创建独立本地提交，并主动推送到 GitHub 的 `seo-rebuild`。将推送和远端核对纳入本轮交付。全量验收的安排独立于阶段推送，推送时机以用户关于本次推送的最新明确指示为准。

推送后核对以下内容。

- 完整 Commit SHA。
- 远端分支 HEAD。
- 修改文件列表。
- Migration 变化。
- 本地自动化测试和对应提交的 GitHub CI 结果。
- 遗留问题。

## 八、禁止事项

- 禁止重新创建独立 SEO Runtime。
- 禁止重新创建独立 LLM Provider 管理系统。
- 禁止绕过 ARTEX Agent Registry。
- 禁止建立第二套 Skills 和 Tools 管理体系。
- 禁止重新引入渗透测试业务。
- 禁止修改 main。
- 禁止覆盖已验收提交。
- 禁止擅自删除历史数据库对象。
- 禁止未经授权执行生产站点写入。
- 禁止为了通过测试而删除原有测试。
- 禁止只修改 UI 而不实现后端业务逻辑。
- 禁止只增加接口而没有实际调用链。
- 禁止用模拟数据冒充真实外部服务验收。

## 九、每次开发必须交付的结果

完成每个阶段后，输出：

1. 本次使用的基线 SHA。
2. 实际修改的文件清单。
3. 原架构复用情况。
4. 新增功能和调用链。
5. 数据库 Migration 变化。
6. 安全与权限影响。
7. 自动化测试及真实外部服务测试结果。
8. 未完成事项。
9. 已知风险。
10. GitHub 提交 SHA。
11. 下一阶段建议。

## 十、本项目的最终原则

ARTEX 是底层平台，SEO 是专业业务。

所有后续工作都必须围绕这一原则：

- 一套 Runtime。
- 一套 Agent 体系。
- 一套 Skills 体系。
- 一套 Tools 体系。
- 一套 MCP 管理体系。
- 一套 LLM 管理体系。
- 一套任务与权限体系。
- 一套 WordPress Bridge 标准。
- 多个独立 SEO 站点任务。

不要为了完成某个 SEO 功能而破坏已经统一的底层架构。

**当前开发基线取通过 CI 且包含 `778419db` 的最新 `origin/seo-rebuild` HEAD。**

本提示词用于建立长期开发约束，不代表本轮已经获得修改代码、数据库或生产环境的授权。每项具体开发仍须遵守其独立任务说明和验收要求。把这份提示词放在 ARTEXSEO 项目的 Codex 项目指令或 `AGENTS.md` 中，作为长期约束。

另外，建议以后每次开发任务开头再附加一句：

> 严格遵守 ARTEXSEO 最新开发基线和长期执行规则。开始前先核对 GitHub 远端 HEAD、分支和工作区，不要假设旧基线仍然有效。先审计现有实现，再执行本次明确授权的开发任务。不得修改 main，不得覆盖已经验收的提交。

每次开发都要获取 `seo-rebuild` 最新远端 HEAD，并核对该 SHA 的 CI 与历史。
