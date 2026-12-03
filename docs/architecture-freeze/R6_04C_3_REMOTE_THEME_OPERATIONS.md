# R6-04C.3 跨服务器主题运营

审查基线为 `8bf456243a8e8cb424b3cee38b6961d5de8cfd07`。

## 站点侧 Worker

`artexseo-theme-worker` 使用原主题代际存储、原子切换、操作回执与条件恢复。将 Worker 的代际存储与它负责的 WordPress 主题放在同一文件系统。Worker 配置固定安装 UUID、节点身份、站点、主题、策略修订、允许路径与文件。远程入口使用 HTTPS 双向 TLS。中心端另以每个 Worker 的 HMAC 密钥签名请求，并冻结安装、节点、任务、版本及操作身份。上传包使用原审核和文件摘要合同。

在中心端的 `ARTEX_SEO_THEME_SOURCE_CONFIG` 站点配置中登记 `remote_workers`。每个元素填写 HTTPS 源地址 `endpoint`、`scope.installation_id`、`scope.worker_id`、`key_file` 和 `tls`。TLS 配置提供客户端证书、私钥和受信 CA 文件，可用 `peer_sha256` 绑定对端证书指纹。站点侧配置使用对应的 Worker 服务端证书和客户端受信 CA。密钥与私钥存放在各服务器的受限文件中。启用受信证书或 HMAC 密钥的轮换重叠后，再更新另一端信任并收回旧凭据。

中心端的 `store_root` 保存隔离预览的代际镜像。启用前用当前受信任主题树初始化镜像，使初始版本摘要与 Worker 一致。后续已预览的代际可直接成为下一次预览的受信源。外部更新导致镜像缺少确切源版本时，目录显示等待相同版本的隔离预览源。先从受信任主题备份补齐该代际，再让调度重试。隔离渲染器与生产 Worker 分开运行，模型输入使用主题策略明确允许读取的源码。

工作流继续使用原 Scheduler、Site Task 和发布 Intent。远端响应未知时按已签名的原 operation ID 核对回执。正式发布和恢复都要通过现有 Bridge 安装身份、站点权限、源版本、条件更新和公开回读门禁。WordPress Bridge 继续提供站点身份、目录与原生模板合同。

生产写入和真实外部供应方验收按项目试点条件另行记录。WRT-30 延续既有准入。

Worker 的 JSON 配置继续使用 `root`、`key_file` 和 `policy`。远程模式在 `remote` 内配置 `listen`、`installation_id`、`worker_id` 和服务端 `tls`。用 `artexseo-theme-worker -config <配置文件> -initialize-from <受信任主题目录>` 初始化代际存储，再以同一配置启动服务。站点策略修订变更时同步应用 Worker 的对应策略修订。轮换时可在 `remote` 中指定 `previous_key_file` 和具备截止时间的 `previous_key_valid_until`。

隔离 HTTPS 验收使用独立 Worker 进程及真实双向 TLS，覆盖请求重放、密钥轮换、连接身份、文件范围、CAS、进程重启和丢失响应后按原操作查询。真实 VPS 上的网络与部署配置需在独立试点验收。

## 大规模影响范围

站点目录策略可设置 `max_impact_routes`，默认 100，最高 512。Bridge 安装侧的 `ARTEXSEO_BRIDGE_TEMPLATE_MAX_IMPACT_ROUTES` 也必须允许对应规模。单批上限为 12，257 条路由分成 22 批，512 条分成 43 批。目录尚未覆盖完整时继续取证，影响范围超过站点策略时等待调整。

新版批次证据将有序完整清单、来源和授权版本、候选、视口及有效期写入原工作流的账本。每批截图单独归档。视觉审核按批读取截图。发布许可检查完整的预览和审核证据，发布后和恢复后按完整清单分批读回。每个共享对象沿用一个 apply 操作，条件恢复继续使用该操作身份。

`batch_window_minutes` 默认为 20 分钟，最高 180 分钟。超过 100 条路由时至少配置 60 分钟。最终准入受最早批次截止时间约束。进程恢复使用已持久化的有效进度，证据过期时按原退避策略重新取证。新版发布仍在原任务期限内执行。取证或源版本复核超时会保留安全等待或进入明确终态。

`0062_seo_template_batch_capacity.sql` 扩展批次持久化的编号范围。旧固定目标、原单批发布和旧签名证据继续使用原合同。使用 `ARTEX_WP_LARGE_TEMPLATE_CASES=1 ARTEX_WP_FIXTURE_REQUIRE_BROWSER=1 bash integrations/wordpress/test/isolated.sh` 触发 257/512 路由的真实隔离 WordPress 和 Chromium 扩展验收，模型调用使用隔离夹具。
