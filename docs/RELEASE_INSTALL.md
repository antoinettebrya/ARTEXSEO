# ARTEXSEO R6-RC1.1 安装、升级和恢复

R6-RC1.1 的候选版本为 `v1.0.0-rc.2`。正式安装从经过核验的发布清单取对应制品。手动运行发布工作流得到的清单标注 `published: false`，其中的镜像由工作流提供 OCI 归档。

[ARTEXSEO 发布](https://github.com/antoinettebrya/ARTEXSEO/releases) · [支持](https://github.com/antoinettebrya/ARTEXSEO/issues)

## 1. 核对制品

把同一版本的 `release-manifest.json`、`SHA256SUMS` 和选用的 ZIP 下载到同一目录。清单记录完整提交、中心和预览镜像摘要、13 个 Skills 的摘要、Go 和 Web 组件、Bridge 版本、迁移版本及支持范围。整体校验需取齐清单列出的文件：

```bash
sha256sum --check SHA256SUMS
```

macOS 使用 `shasum -a 256 -c SHA256SUMS`。使用 GitHub CLI 核验使用的 ZIP 的构建出处：

```bash
gh attestation verify artexseo-install-1.0.0-rc.2.zip --repo antoinettebrya/ARTEXSEO
```

按实际安装平台选择 Linux 或 macOS 的中心 ZIP。镜像和 Theme Worker 支持 Linux amd64、arm64。Windows 使用 Linux 容器或 WSL2。安装 ZIP 包含 Compose、配置示例、生成版加载器和隔离预览组件。Bridge ZIP 通过 WordPress 的插件安装入口上传。

## 2. 启动中心服务

解压安装 ZIP，在部署目录复制 `.env.example` 为 `.env`，设置新 PostgreSQL 密码，限制配置和密钥的文件权限。将清单的 `images.center` 原样填入 `ARTEXSEO_IMAGE`。按需设置持久存储和可信代理。

```bash
docker compose pull
docker compose up -d --wait
curl --fail --silent http://127.0.0.1:8787/api/health
```

`/api/health` 可检查服务是否响应。请登录工作台核对运行版本。在本机打开 `http://127.0.0.1:8787`，完成初始化并授权站点。反向代理部署时填写 `ARTEX_SEO_PUBLIC_ORIGIN`。完成真实 WRT-30 后按试点记录准备权限受限的 `site-config/pilot.json`，再启用 `ARTEX_SEO_WORDPRESS_RELEASE_PILOT`。备份恢复演练的脱敏报告摘要登记在 `site-config/backup-rehearsal.json`。服务使用 PostgreSQL 16，启动时执行原迁移机制。保留 PostgreSQL 数据、`data` 及 `keys`。数据库中已加密的凭据依赖对应密钥恢复。仅允许经过认证的操作员管理连接。 [单站外部试点](architecture-freeze/R4_03_EXTERNAL_PILOT.md) · [单站上线与恢复](architecture-freeze/RC1_SINGLE_SITE_READINESS.md)

对于 `published: false` 的候选，使用工作流下载的实际 OCI 归档。先将其镜像清单摘要与 `release-manifest.json` 对照，再将本机架构导入 Docker。下例用于 Linux amd64，ARM64 使用 `arm64`。

```bash
skopeo inspect --raw oci-archive:artexseo-center.oci.tar | sha256sum
skopeo --override-os linux --override-arch amd64 copy oci-archive:artexseo-center.oci.tar docker-daemon:artexseo-center:rc2-local
export ARTEXSEO_IMAGE=artexseo-center:rc2-local
docker compose up -d --wait
```

预览镜像可用同样方式从 `artexseo-preview.oci.tar` 导入，随后设置 `ARTEXSEO_PREVIEW_IMAGE` 指向本地标签。导入前保存各自的 OCI 摘要核验记录。

也可解压平台 ZIP，按其中 `config.example.json` 配置 PostgreSQL，然后在解压目录执行 `./start.sh`。平台 ZIP 已包含静态工作台和专用 Skills。模型和供应方使用中心原配置。WordPress 的首次连接验证、站点策略和试点验收单独执行。

## 3. WordPress Bridge 与 Theme Worker

首次接入时，先在 ARTEXSEO 的「站点与页面」登记 WordPress 的 HTTPS 地址。安装并启用与发布清单一致的插件后，用 WordPress 管理员账号打开「设置 → ARTEXSEO Bridge」，生成并复制连接码。插件准备专用账号、应用密码和签名密钥。专用账号的初始权限为 `read` 和 `edit_posts`。

在 ARTEXSEO 选中已登记的站点，将连接码粘贴到 WordPress Bridge 卡片并验证。平台核对 HTTPS 地址，自动绑定所选站点 ID 和 WordPress 安装 UUID，验证安装身份和能力，再加密保存凭据。连接码含有凭据，仅在管理后台签发时显示。请在 15 分钟内直接粘贴到 ARTEXSEO 的连接表单。配对前重新签发会撤销旧码。旧安装仍可使用已经部署的私有配置和 ARTEXSEO 的「旧版插件手动连接」。新内容、媒体和更新继续经过同一 Bridge 的发布授权、签名、幂等、CAS 与回读。WordPress V1 用于历史读取。 [专用角色与连接配置](architecture-freeze/R4_03_EXTERNAL_PILOT.md)

系统管理员使用同一个后台配置站点和模型。「SEO 数据同步」按站点设置数据源。页面采集只需启用并保存，读取站点已批准的公开路径。Google Search Console 和 DataForSEO 分别使用自己的凭据。模型在「大语言模型 → SEO 模型绑定」配置。部署配置中的 `ARTEX_SEO_SHARED_TASKS=1` 启动 SEO 任务提交和同步调度。内容生产与自动发布在「SEO 工作空间」设置，发布继续使用站点当前的 Bridge 能力和试点授权。 [搜索数据源和主题增长](architecture-freeze/R6_04A_SEARCH_AND_TOPICS.md)

单人部署可以设置 `ARTEX_SEO_SINGLE_OPERATOR=1`，统一使用工作台管理员账号，停用站点成员登录和已有成员会话的访问。登录后默认进入「SEO 总览」查看全部站点。「SEO 目标」可浏览全部站点，提交时选定一个启用的站点。

默认沿用站点现有 SEO 输出。若站点使用 WordPress 核心标题输出，在确认没有 SEO 插件接管后，可在站点私有配置中启用 `ARTEXSEO_BRIDGE_SEO_METADATA_ENABLED`，并由站点所有者在中心发布策略中选择 Bridge 原生输出。WordPress 连接会报告适配器能力。启用 Yoast、Rank Math 等冲突插件时保留原插件输出，Bridge 拒绝新的 SEO 字段操作。经典主题需调用 `wp_head()` 并声明 `title-tag`。 [SEO 字段部署与验收](architecture-freeze/RC1_SEO_FIELDS.md)

Classic 文件发布需要站点侧 Theme Worker。解压适配 VPS 架构的 Worker ZIP，运行 `artexseo-theme-worker -version` 核对版本。以专用用户安装 `worker.example.json` 和 systemd 示例。填入该站点的唯一 Worker 身份、安装 UUID、授权路径、主题、文件列表和策略修订。密钥以只读私有文件保存。Worker 用 HTTPS 双向 TLS 验证中心端，用独立操作密钥核对操作许可。所有节点需要同步时钟。

Worker 与 PHP 使用不同的系统账号，Worker 服务继续使用 `UMask=0077`。代际存储根由 Worker 所有，赋予 PHP 到达 `current` 所需的逐级目录遍历权限，例如 Worker 持有的根目录可使用 `0711`。已验证代际内的目录和文件分别可读至 `0755` 和 `0644`，PHP 以只读权限访问主题文件。操作回执、运行目录、配置和密钥仍由 Worker 私有目录及文件权限保护。安装及升级后，使用 PHP 的实际账号检查当前代际和嵌套样式，再在隔离站验证发布与恢复。

在同一文件系统初始化工作目录，并让 WordPress 指向经过验证的当前代际。把安装 ZIP 的 `artexseo-theme-artifact-loader.php` 安装为该站点专用 MU 插件，按以下文档设置代际路径和主题名称。多节点使用同一安装 UUID、独立节点身份及凭据。 [Theme Worker 运维合同](architecture-freeze/R6_04C_3_REMOTE_THEME_OPERATIONS.md)

## 4. 隔离 Classic 预览与浏览器回读

预览组件处理当前单主题 Classic PHP 和 CSS 的隔离渲染。需要操作员提供脱敏、可重建的独立 WordPress 拷贝。该拷贝应匹配待验公开路由、活动主题、固定链接和展示内容。其数据库独立，移除生产凭据、生产应用密码、外部服务插件和定时任务。Child 主题、需要运行页面脚本的展示、Block 与 Elementor 不使用这个预览包。已有验证的定制渲染器仍可通过原 `preview_executable` 合同独立接入。

在安装目录的 `preview` 下面，复制 `browser.example.json` 为 `browser.json`，复制 `wordpress-config.example.php` 为 `wordpress-config.php`。两份配置的站点、主题、镜像绝对路径必须相同。浏览器配置将专用快照域名绑定预览容器 IP，将公开域名绑定到预先核对的 HTTPS 地址。配置的路由和文件是浏览器的执行限界，支持最多 512 条路径，每次请求最多 12 条。公网地址变化需要更新该绑定并核验连接。

生成独立的 32 字节十六进制预览密钥，分别提供给浏览器及脱敏快照。使用 `browser.json` 配置的文件路径及 WordPress 配置的路径。浏览器容器以 UID 1000 读取其自用密钥文件，文件权限设为 0600。WordPress 的拷贝密钥需仅可由其 PHP 账户读取。密钥与站点侧正式 Worker 的操作密钥独立。按 `preview/compose.yml` 创建镜像目录、套接字目录、独立 WordPress 文件及数据库。套接字目录由 UID 1000 持有，权限 0700。配置的已验证主题代际镜像由中心写入，浏览器和快照只读挂载。

在脱敏 WordPress 快照的 `wp-content/mu-plugins/` 中安装 `preview/wordpress/artexseo-preview-loader.php`。保持该文件由部署用户控制并允许 PHP 读取。将清单的 `images.preview` 填入 `ARTEXSEO_PREVIEW_IMAGE`。准备 WordPress 的独立数据库及正常运行的站点快照后启动：

```bash
docker compose -f preview/compose.yml up -d
```

预览 WordPress 没有公开端口，并使用与浏览器分离的内部网络。浏览器在限权容器中运行，禁用页面脚本、服务 Worker 和下载，仅发送获准源的只读页面和静态资源请求。部署时把浏览器网络出站限制为配置的公开站点和快照。预览访问由短期签名绑定候选代际。Worker 在实际 WordPress 中渲染 1440 和 412 像素视口，并独立采集和校验样式资源、截图和计算值。浏览器侧没有中心数据库、站点写入或 Docker 主机凭据。

将 `worker/center-themes.example.json` 复制为部署目录下的 `theme-config/center-themes.json`，按照真实站点填入。中心配置使用 `/usr/local/bin/artexseo-preview`，以 Unix 套接字连接预览容器。设置与前述相同的镜像和套接字目录，再启动中心：

```bash
docker compose -f compose.yml -f preview/center.compose.yml up -d --wait
```

预览进程使用专用的持久套接字目录。服务重启时先取得该目录的进程锁，只有确认为同一所属 UID 且无监听的 Unix 套接字才按原路径回收。目录冲突时先核对容器实例、挂载路径及所有者。

证据不足、主题版本不同、快照未准备或无法独立回读时，任务将等待或进入明确的失败状态。常见排查顺序是检查套接字、浏览器与 WordPress 日志、已验证代际、精确公开路由、TLS 和资源版本。快照不可访问时保留原发布版本。

## 5. 升级和回退

RC2 升级演练以已验收的 `v1.0.0-rc.1` 制品和迁移 0064 为起点。请从旧版工作流取得原清单和原制品。 [RC1 验收记录与制品](https://github.com/antoinettebrya/ARTEXSEO/actions/runs/47276114753)

升级前暂停站点自动运行，核对是否有未确定的发布、恢复或回执查询。完成现有对账后停止中心服务并记录已验证的上一个制品和摘要。备份 PostgreSQL、`data`、`keys`、站点授权配置、部署配置和主题代际存储。为 WordPress 分别生成其数据库和文件备份。主题 Worker 的版本、配置及操作回执也纳入备份。

在隔离环境先用备份演练升级和 HTTP 健康检查。以清单中固定摘要更新 `.env`，然后拉取并重建所需服务。复查当前版本、站点连接、历史任务、待对账操作及审计记录，再恢复站点策略。部署和迁移期间保留旧镜像。不要清空卷、删除历史表或通过手改迁移修复启动失败。

回退时停止中心服务，将数据库、数据、密钥和部署配置恢复到同一个已验证的备份点，再用对应 `ARTEXSEO_IMAGE` 启动。涉及 WordPress 对象或主题版本的回退，先检查原 operation ID 和当前对象，再用原条件恢复合同，避免覆盖独立改动。生产资格仍由 WRT-30 独立验收。故障报告请提供脱敏版本、操作 ID、检查结果和回退状态。

## 6. 从源码复核发行制品

在 `seo-rebuild` 发起 `release` 手动工作流并填写 `v1.0.0-rc.2`，下载 `release-artifacts` 和 `oci-images`。手动工作流只构建和上传 GitHub Actions 制品。可在隔离容器从 OCI 归档导入镜像，并按清单 SHA 测试启动。测试期间由原站点试点规则约束外部调用。

本地复核源码 ZIP 时，可按目标平台设置 `ARTEX_BUILD_VERSION=v1.0.0-rc.2 ARTEX_PACKAGE=1` 后运行 `./build.sh --target linux/amd64`。附加包使用 `python3 scripts/release/package-addons.py --version v1.0.0-rc.2 --output dist`。可复用原 GitHub provenance、SBOM 与 SHA-256 结果核对软件包与源码。

### RC2 单站资格

隔离作业验证分离账号下的主题读取、发布与恢复，验证旧文章缺少 SEO 摘要时由归档证据续接至新任务和独立审核，并验证预览容器异常重启后的候选预览与公开样式回读。以精确提交的作业和制品清单为验收依据。

实际单站仍需登记目标站和授权范围，接通真实模型与数据，核对安装身份和输出适配器，再完成新文、旧文、主题和备份恢复的现场证据。WRT-30 依据该站的试点证据放行。
