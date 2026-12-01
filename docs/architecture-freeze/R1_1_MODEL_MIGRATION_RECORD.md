# R1.1G 模型迁移证据

## 历史实际供应商验收

LLM-R14 于 2026-11-30 UTC 在隔离环境调用了实际 OpenAI Chat 网关。源连接 `2abc09f7-ce5a-4431-8d49-c50bb8493f06` 修订 6，配置和实际响应模型均为 `gpt-6-luna`。有效请求参数为 `max_completion_tokens` 和 `reasoning_effort=none`。单站任务 `1cb570c5-5b6a-4ca5-8629-cf7d290c1a23` 完成五个阶段。历史费用未知。

冻结归档回执 `LLM-R14-回执.json` 的 SHA-256 为 `e0086a6e87e6a0722399846b07242a8db89e9a87745e405373c34b358712aad9`。回执的 `published_source_commit` 为 `0450d70d9a118246e66a949df2cc976f92aeb576`。 [原验收记录](https://github.com/antoinettebrya/ARTEXSEO/blob/86c605161dce6b2886070d60a905edb3b40d662a/docs/seo-os-rebuild/LLM_REUSE_VALIDATION.md#llm-r14--实际供应商验收)

## R1.1 隔离 PostgreSQL 重放

2026-12-01 从冻结回执提取已核对的协议、模型、参数、角色及原修订，使用共享 `SaveProfile`、角色绑定、`FreezeSEOModelBinding` 和 `ResolveSEOProfile` 重放。五个角色在同一隔离库产生绑定修订 1，固定到本次库内 Profile ID `1`、配置修订 `2`。每组快照回读原模型和参数，输出预算上限为 768 Token。

| 角色 | 历史角色修订 | 隔离绑定修订 | 隔离 Profile ID 与修订 |
| --- | --- | --- | --- |
| `seo_master` | 2 | 1 | `1 / 2` |
| `seo_goal_analyzer` | 2 | 1 | `1 / 2` |
| `seo_planner` | 2 | 1 | `1 / 2` |
| `seo_technical` | 3 | 1 | `1 / 2` |
| `seo_qa` | 3 | 1 | `1 / 2` |

本次回执仅提供模型与调用参数。隔离重放使用保留域和测试凭据，生产端点和旧加密凭据的转配以及新版对实际供应商的连通验证仍待对账。表中的 Profile ID 属于临时验收库。实际费用继续按未知记录。
