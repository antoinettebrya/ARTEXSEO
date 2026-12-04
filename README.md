# ARTEXSEO

ARTEXSEO 是建立在 ARTEX 共享运行时上的站点 SEO 工作台。每个站点有独立任务、授权、证据和发布历史。站点策略决定可自动使用的数据源、可写目标和发布额度。

- 通过现有模型配置和 13 项 SEO Skills 完成研究、写作、独立审核、修复、配图和视觉审核。
- 由 Go 后端读取和归档 Search Console、DataForSEO 与 WordPress 页面证据。
- 通过同一个 WordPress Bridge 执行获准的内容、媒体和模板操作，并独立回读、对账和条件恢复。
- 通过站点侧 Theme Worker 管理获准的 Classic 主题代际。支持按影响范围分页验证和多节点回读。

[发布制品](https://github.com/antoinettebrya/ARTEXSEO/releases) ·
[问题与支持](https://github.com/antoinettebrya/ARTEXSEO/issues) ·
[seo-rebuild CI](https://github.com/antoinettebrya/ARTEXSEO/actions/workflows/ci.yml?query=branch%3Aseo-rebuild)

## 安装和升级

部署前核对发布清单、Git SHA 和镜像摘要。解压安装包后，按手册配置 PostgreSQL、持久数据目录、服务密钥、WordPress Bridge 和可选的隔离预览环境。启动后可为站点设置模型、证据来源及运行策略。 [安装与恢复手册](docs/RELEASE_INSTALL.md)

源码开发使用唯一开发分支 `seo-rebuild`：

```bash
git clone --branch seo-rebuild https://github.com/antoinettebrya/ARTEXSEO.git
cd ARTEXSEO
cp .env.example .env
# 按安装手册设置数据库密码后启动
docker compose up -d --build
```

容器默认在 `127.0.0.1:8787` 提供工作台。使用反向代理对外提供 HTTPS 时，设置可信代理并保留本地端口绑定。系统默认不具备外部站点写入资格，WordPress 生产试点按项目验收条件单独放行。

## 架构和许可证

ARTEXSEO 复用 ARTEX 的任务、Agent、工具、Skills、MCP、模型和权限体系。历史 ARTEX 代码、Go 模块路径及许可证延续保留。 [项目约束](AGENTS.md) · [架构总纲](docs/architecture-freeze/04_TARGET_ARCHITECTURE.md) · [GNU AGPLv3](LICENSE)
