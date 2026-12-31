# session2obesidian 中心服务器开发交接

- 交接日期：2026-12-30
- 目标：把下一步开发迁移到常开的中心服务器，改为“设备轻量采集上传 + 服务器统一加工”的架构。
- 本文件不包含任何 API Key、Git Token、WebDAV Token 或真实会话内容。新环境请重新生成凭证。

## 最新进展（2026-12-30）

- P2 设备端 Agent 已完成并提交：`8f5bf73 feat: add cross-platform device agent and bundle protocol`（Linux/macOS/Windows 交叉编译通过）。
- P3 服务器接收与原始归档已完成并提交：`6ff005c feat: implement center server ingest and raw archive (P3)`。
- P4 中央加工与 Git 发布已完成并提交：`7c56a86 feat: implement center processing and git publishing (P4)`：
  - `internal/center/`：物化 raw 视图、`process_jobs` 队列/重试、调用现有 `app` 扫描/脱敏/渲染/知识关联、`gitsync` 提交推送与远端对账恢复。
  - `internal/store/queue.go` 及中心存储方法：标题、增强、预算、人工决定、回填 run 持久化。
  - 配置兼容 `sources_roots: []`，LLM 未配置时完全离线。
  - 真实部署验收：中心服务器配置 `/etc/s2o-server/config.yaml`，处理来自 `dev-1` 的真实 bundle（20 文件，sha256 `389cab08...`），生成 14 个 session 笔记到 `/var/lib/s2o/vault/raw-sessions/<设备展示名>/`，成功推送到 `github.com/flyhigao/obsidian_1` `main`；`s2o-server status --json` 显示 batch `processed`、job `succeeded`、20 raw files/blobs，再次 `run --once` 无重复处理。
- 设备命名规则（2026-12-29 更新）：agent bundle manifest 采集 `hostname`、`ip_address`、`ip_static`；非 DHCP 时展示名为 `<hostname>-<完整IPv4>`（如 `lxd-ubu2204-192.168.2.97`），DHCP 时展示 `<hostname>-<IPv4前三段>`（如 `lxd-ubu2204-192.168.2`，不展示动态第四段）；无有效 IPv4 时只用 hostname；中心配置可省略 `device_name` 自动生成。已迁移原 `raw-sessions/center-server/` 笔记与数据库路径。
- 标题与词表修复（2026-12-29，提交 `703bde7`、`40baa43`、`32ba2a9`、`b51e81e`）：
  - 标题输入统一为 user 消息前 10 条 + 后 10 条（不超过 20 条则全部；跳过重复正文与 assistant；单条最多 200 字符，总计最多 4500 字符），不再把整段对话/工具输出/URL 扔给模型。
  - DeepSeek 标题端点发送 `thinking: {"type":"disabled"}` 且 `max_tokens=128`，修复 reasoning 耗尽输出导致空标题。
  - 新增 `s2o retitle --config <cfg> --session <id>` 与 `s2o-server retitle --config <cfg> --device <id> --session <id>`；已对 14 个真实会话重生成标题并推送 vault，raw 路径/锚点保持不变。
  - 词表 `data-sync` 移除 `同步`/`sync` 别名，当前词表版本 2；JSON 中 `"sync": false` 不再误触发“数据同步”标签。
  - 相关验证：`go test ./internal/app ./internal/llm ./internal/knowledge` 及全量 `go test -count=1 ./...` 通过。
  - 实测发现并修复两个旧 vault 迁移兼容问题：`validateRemoteState` 不再因远端旧版无管理块 raw 笔记阻塞推送；`RebuildProjectNote` 遇到未由当前 state DB 管理的旧项目页时保留而不覆盖（均补回归测试）。
- Phase 4.2 外部技术/主题库与语义标签已实现并生产验证（2026-12-29）：
  - 新增 `internal/taxonomy`（下载并规范化 `east-interactive/technology-taxonomy` 2026.10.7 与 `github/explore` commit `661c2d84`）、`internal/tagging`（**不做关键词候选预选**：自由语义抽取 → 证据校验 → 跨块合并 → 标题/目标/候选最终筛选；支持 role/action/evidence quote 校验、未知技术 `model-extension` 落盘、chunk/final 缓存、简单文本行（`TAG|...` / `FINAL|...`）自动重试、失败保留旧标签）。
  - `internal/store/tags.go` 新增 `tech_taxonomy`、`session_tech_tags`、`session_tag_state`、`tag_generation_cache`；schema version 6 为 `session_tech_tags` 增加 `role/action/evidence_refs_json` 并兼容迁移，`ReplaceTechTaxonomy` 保留 model-extension 条目，新增 `UpsertTechTaxonomyEntry`。`scan` 对新会话和标签过期会话生成标签，失败不阻塞并写入 issue；`render.RenderRawNote` 支持显式 Tags 覆盖旧 match tags；新增 `tags_generated/tags_failed/tag_llm_calls/tag_cache_hits` 统计。
  - 新 CLI：`s2o-server taxonomy sync --config <cfg> [--json]` 与 `s2o-server tags rebuild --config <cfg> (--all | --session <id>) [--json]`。配置段 `taxonomy` 默认 `enabled: false`，`prompt_version` 默认 `tags-v4`，`max_primary_tags=5`、`max_supporting_tags=3`；其余字段见 `PLAN.md` Phase 4.2；启用时未单独配置模型则继承 `title_model`。
  - 真实外部库同步已验证：`taxonomy_technologies=1467`、`github_topics=1286`（合并 179）、`stored_entries=2500`，version=`tech:2026.10.7+topics:661c2d84+ce0a88e8ec70`。
  - 生产 `/etc/s2o-server/config.yaml` 已启用 `taxonomy.enabled: true`（备份 `/etc/s2o-server/config.yaml.pre-taxonomy.bak`）；真实模型（`http://172.20.16.90:8080/v1-openai` / `zxai`）`tags rebuild --all` 已跑通 14/14 会话、0 failed；首次 3 例非严格 JSON 失败已通过重试修复；2026-12-30 进一步将模型输出改为不需要 JSON 转义的简单文本行协议 `tags-v4`（`TAG|...` / `FINAL|...`），并全量重建验证（备份 `rebuild-20261230-014239`：14/14 成功、0 failed、35 条标签，session 7 恢复 2 条标签）。14 篇 raw note frontmatter 已更新为语义标签。
  - 相关测试：`go test ./...`、`go vet ./...`、`go build ./cmd/s2o-agent ./cmd/s2o-server` 通过；新增 `internal/taxonomy/taxonomy_test.go`、`internal/tagging/tagging_test.go`、`internal/render/tags_test.go`。
- 文档已更新：`design.md` 增加中心服务器模式与 Phase 4.2 最新实现状态，`UC.md` 增加 UC-23/A27 与 Phase 4.2 实现，`PLAN.md` 增加 Phase 4.1/4.2 并记录生产回填，`HANDOFF.md` 记录本状态。
- Phase 5 部署与运维已完成并真实验收（2026-12-30）：
  - 新增 `deploy/systemd/s2o-server.service`，已安装到 `/etc/systemd/system/s2o-server.service` 并以 `s2o` 用户 enable/start；`ExecStart=/usr/local/bin/s2o-server run --config /etc/s2o-server/config.yaml --interval 30s`。服务日志确认 `run` 每次成功扫描/处理。`/etc/s2o-server/{config.yaml,vocab.yaml,install_id}` 为 `root:s2o 0640`，`/var/lib/s2o/{archive,quarantine,vault,work,state.db,s2o.lock}` 归 `s2o:s2o`，`/var/lib/s2o/.ssh` 已配置并验证 `git ls-remote origin`。
  - 新增 `deploy/nginx/s2o-webdav.conf`，已安装到本机 `/srv/nginx/conf.d/` 并通过 `webgate` 容器 `nginx -t`/reload；`/etc/frp/frpc.toml` 的 `s2o_webdav` 已从 `localPort=8790` 改为 `80`，frpc 已重启。实测 `Host: s2o.codet.net` 到 `http://127.0.0.1/dav/dev-1/` 返回 dufs 401（没有绕过 nginx），DELETE 返回 405；nginx 监听 `0.0.0.0:80`，dufs 仅 `127.0.0.1:8790`。
  - 新增 `scripts/backup-center.sh`（SQLite 在线 backup API + archive tar.gz + vault tar.gz + config 副本 + SHA256SUMS，默认保留 5 份、支持 `--dry-run`、`--keep`、`-c`），已真实运行验证：备份 `backup-20261230-022102`，`vault-head.txt` 正确记录 vault HEAD `5f152e4...`，SQLite `integrity_check=ok`，归档内容与 SHA256SUMS 校验通过；root 运行备份不会改写 vault `.git/index`。
  - 新增 `deploy/README.md`：中心服务器部署/权限/systemd/SSH、nginx+frpc 边界、设备 Agent Linux/macOS/Windows 安装与调度（`schedule install/uninstall` 默认 dry-run，`--apply` 才生效）、备份恢复、日志、quarantine、配额/保留、WebDAV Token/标题模型 Key/Git Deploy Key 轮换与验收清单。
  - Phase 5 回归全部通过：`go test -count=1 ./...`、`go test -race -count=1 ./...`、`go vet ./...`、`go build ./...`。
  - 本机仍有两个已知前置边界：生产 `dufs` 继续由 `s2o-dufs.service` 运行；`frps` 公网入口/证书依赖外部服务，本机无法直接重配，已在部署文档中列为验收项/边界。
- Agent 多平台发布包（2026-12-30）：`scripts/build-agent-release.sh` 支持 `--version`、`--out-dir`、`--targets`（默认 Linux/macOS/Windows amd64+arm64），版本通过 `-X main.version` 注入；每个 tar.gz/zip 顶层目录含二进制、`config.example.yaml`、`README.txt`、`VERSION`，同时输出原始二进制与 `SHA256SUMS` 并自动校验；`hostinfo` 的 Linux 专用测试拆到 `internal/hostinfo/hostinfo_linux_test.go`，保证 macOS/Windows 测试包可编译。
- 发布与部署脚本（2026-12-30）：新增 `scripts/deploy-center.sh`（`--dry-run` 预演；构建或 `--bin` 已有二进制、创建用户/目录与权限、以 s2o 校验配置、安装 systemd 服务并重启验证、安装/重载 nginx、检查 frpc；支持 `--skip-nginx`、`--no-restart`），新增 `deploy/agent/config.example.yaml` 与 `deploy/agent/README.txt` 并打包进客户端发布包；`README.md`/`deploy/README.md` 已补充用法。GitHub Release `v0.1` 已创建并上传 13 个资产（tag `v0.1` 指向 README 提交 `508ceba`）；本轮脚本完成后另建 tag `0.1`。Win64 用 `dist/release/s2o-agent-windows-amd64.exe`/`.zip`；Apple Silicon Mac mini 用 `s2o-agent-darwin-arm64`/`.tar.gz`，Intel Mac mini 用 `s2o-agent-darwin-amd64`/`.tar.gz`。
- v0.2.0 发布与部署脚本（2026-12-31）：
  - 新增 `scripts/build-release.sh`：一次构建 Agent（linux/darwin/windows × amd64/arm64）、服务端（linux amd64/arm64，含 systemd unit 与 VERSION）与 `s2o-deploy-scripts-<version>.tar.gz`，生成并校验 `SHA256SUMS`；`scripts/build-agent-release.sh` 保留用于仅构建 Agent。
  - 新增 `scripts/deploy-agent.sh`（本机或 `--host USER@HOST` 远程安装/更新 Agent，备份旧二进制，执行 `config-check`、`run --dry-run`，默认安装 5 分钟用户级调度；不覆盖 config/token）与 `scripts/deploy-server.sh`（`deploy-center.sh` 的入口别名）。`deploy-center.sh` 支持 `--version` 并注入服务端版本。
  - 当前版本号更新为 `0.2.0`（支持 `-X main.version` 注入）；完整构建产物在 `dist/release/`，已生成最新发布包并校验。
- 下一步：后续按 `deploy/README.md` 定期备份、监控 journald/磁盘并轮换临时复用的 Git SSH key；设备端可分发带 `config.example.yaml`/`README.txt`/`VERSION` 的新版发布包。

## 1. 源码仓库与基线

- 仓库：`https://github.com/flyhigao/session2obesidian.git`（SSH：`git@github.com:flyhigao/session2obesidian.git`）
- 分支：`main`
- 当前基线提交：Phase 4.2 基线 `32c1902`（P2 `8f5bf73`、P3 `6ff005c`、P4 `7c56a86` 及标题/命名/词表/标签修复均已提交到 `main`）；Phase 5 部署与文档提交见 `git log`
- Go 模块：`github.com/flyhigao/session2obesidian`
- Go 版本：`go 1.25.5`
- 本地原工作目录：`/home/gao/agent/session2obesidian`（仅作记录，新开发在中心服务器重新克隆）

推荐在中心服务器执行：

```bash
git clone https://github.com/flyhigao/session2obesidian.git
cd session2obesidian
git checkout main
git log -1 --oneline   # 以最新提交为准，Phase 5 开始前基线 b51e81e → Phase 4.2 基线 32c1902
go test -count=1 ./...
go vet ./...
```

交接时仓库工作区干净，交付前已通过：

- `go test -count=1 ./...`
- `go test -race ./... -count=1`
- `go vet ./...`
- `go build ./cmd/s2o`

已有设计/需求文档都在仓库内，接手后先读：

- `REQ.md`：原始需求
- `design.md`：当前完整设计说明，重点是 §1.2 中心服务器模式、§3 身份与恢复、§4 知识关联与可选模型、§6 Git 发布协议、§7 实施顺序
- `UC.md`：用例与验收场景 A01–A27

## 2. 已有实现概览（保留单机模式；中心模式已完成 P2–P4）

当前仓库同时保留**单机完整客户端** `cmd/s2o` 与**中心服务器模式** `cmd/s2o-agent` / `cmd/s2o-server`。单机模式已完成 P0 与 P1 阶段 1–4 的代码和隔离测试；中心模式 P2–P4 已实现并在本机实际部署验证：

- 来源：Pi、DSH，允许通过适配器扩展额外来源（`internal/source`）
- 解析、会话过滤、稳定快照、活动门控、脱敏、标题生成（`internal/app`、`internal/redact`）
- 词表、概念/别名匹配、关系检测、证据锚点、知识导航渲染（`internal/knowledge`、`internal/render`）
- v2 隐藏管理块、Fork 授权、重建、写入权交接 `transfer`、规则热升级（`internal/app/{ownership,transfer,rebuild,fork,rules}.go`）
- 本地 SQLite 状态库与数据迁移（`internal/store`）
- Git 专用克隆发布协议：事务、受限暂存、自动变基边界、重试、远端对账和所有权校验（`internal/gitsync`、`internal/app/sync.go`）
- 可选 LLM 增强：显式授权、UTC 日预算、缓存、候选审批、迟到/撤权处理（`internal/llm`、`internal/app/enhance.go`、`internal/store/enhance.go`）
- 历史回填：预览、范围确认、中断续做、幂等（`internal/app/rebuild.go`、`enhance.go` 中的 backfill 逻辑）
- 调度与平台支持代码：Linux/macOS/Windows 计划任务与活动门控（`internal/platform`、`internal/app/schedule.go`、`activity.go`）

主要可复用模块（中心化后仍建议复用）：

| 包/文件 | 作用 |
|---|---|
| `internal/source/` | Pi/DSH 原始日志发现、稳定读取、规范化、适配器注册表 |
| `internal/redact/` | 版本化脱敏规则引擎 |
| `internal/render/` | Markdown、前置属性、知识点导航、v2 管理块、解析校验 |
| `internal/knowledge/` | 词表、别名、概念匹配、关系与证据、否定/代码块过滤 |
| `internal/app/` | 扫描、编排、所有权、增强、回填、状态等业务逻辑（需要拆出设备端专用部分） |
| `internal/store/` | SQLite schema、会话/消息/锚点/决定/增强/事务表 |
| `internal/gitsync/` | 单发布者的 Git 对账、提交、推送、重试、崩溃恢复 |
| `internal/llm/` | OpenAI 兼容模型调用 |
| `internal/platform/` | 调度安装、锁、平台差异 |
| `cmd/s2o/main.go` | 现有命令行入口 |

### 当前环境边界（重要）

截至 2026-12-30 的真实状态：

- 中心服务器已使用真实配置和凭证完成部署：systemd 常驻服务、dufs/WebDAV、nginx/frpc、SQLite/archive/vault、真实 LLM（局域网兼容端点 `http://172.20.16.90:8080/v1-openai` 的 `zxai`，用于标题和标签）均已启用；备份脚本已实测。
- 设备端 Agent 的调度安装/卸载逻辑通过单测与测试覆盖，Linux/macOS/Windows 下载/安装与调度命令见 `deploy/README.md`；尚未在三类真实设备上逐一验收调度触发。
- 单机模式默认仍不启用外部模型或自动调度；跨两台真实设备的 knowledge vault 交接未做真实验收。
- `frps` 公网入口、TLS 证书和外部网络路由由当前主机之外的服务负责；只能在主机侧确认 frpc 指向 nginx:80、dufs 仅绑定回环，不能在本机修改 frps 服务端配置。
- 没有把本机配置、SQLite、vault 或凭证提交到源码仓库；源码仓库只包含部署模板、脚本和文档。

不要把原设备的配置文件、数据库、Git 凭证直接复制进新仓库。中心服务器应使用新生成的配置和凭证（推荐环境变量或仅本机权限文件）。

## 3. 已确认方向与历史决策（已落地；最终决策见 PLAN.md §0）

用户已明确的新方向：

1. 只在一台中心服务器上部署后期加工逻辑和状态库，避免十几台不同系统的设备都部署 SQLite、Git、解析、脱敏和模型处理。
2. 设备端使用自己写的小程序，把本地 dump 出来的会话压缩后上传到中心服务器。
3. 使用 WebDAV 协议传送文件是可选方案（用户询问是否可行，设计上推荐采用）。
4. 不需要每几分钟更新，每天 **12:00 和 24:00（次日 00:00）** 更新一次即可。

历史推荐方案（已按 PLAN.md §0 落地：复用 dufs WebDAV、新增 `s2o-agent`/`s2o-server`、保留单机模式）：

- **设备端**：只做允许目录的文件发现、稳定检查、哈希、压缩打包、WebDAV 上传、离线重试；不运行解析/脱敏/模型/Git/Obsidian/SQLite。
- **上传内容**：优先上传**原始源文件**，让服务器以后可以修改解析器和脱敏规则并重新处理历史原始归档；不要默认上传渲染后的 Markdown。
- **时间**：按设备本地时区在 12:00 和次日 00:00 执行；睡眠/关机/断网错过时，下次启动或恢复网络补传。
- **服务端**：中心 SQLite/原始归档/加工队列/唯一知识库克隆与 Git 发布/模型调用全部集中到服务器。
- **WebDAV**：可以在服务器内置最小 WebDAV 端点，或让服务器扫描外部 WebDAV 服务的写入目录。

仍建议在开始编码前与用户最终确认：

1. 上传原始源文件还是预脱敏/标准化内容（推荐原始源文件；如果用户优先隐私，可增加可选预脱敏模式）。
2. 时区规则是否按设备本地 12:00/00:00（推荐）。
3. 中心服务器是内置最小 WebDAV，还是复用已有 WebDAV 服务。
4. 是否保留当前单机独立模式作为兼容模式（推荐保留，但新增中心模式作为默认多设备方案）。
5. 是否需要迁移现有设备上已归档/未归档的会话到中心服务器，还是从新上传开始。

## 4. 目标架构

```text
设备 Linux/macOS/Windows
  └─ s2o-agent（轻量程序，可由系统计划任务触发）
       只读扫描允许的 agent 原始日志目录
       确认文件稳定 → 生成本地 tar.gz + manifest.json
       通过 HTTPS WebDAV PUT 到 .part → MOVE 为完成文件
       保存小状态文件（哈希/上次成功时间），失败离线重试，不保存 SQLite
                    │
                    │ HTTPS / VPN / mTLS，按设备独立凭证
                    ▼
中心服务器（常开 Linux）
  ├─ WebDAV/接收层：鉴权、限流、单包大小/配额限制、原子完成检查
  ├─ 原始归档：原始会话文件与 manifest 长期/按策略保留，可按内容哈希去重
  ├─ 加工队列 + 中央 SQLite：解析、脱敏、标题、知识关联、增强、回填、调度
  ├─ 唯一知识库 Git 仓库：单一发布者提交/推送，复用或简化 internal/gitsync
  └─ Obsidian/Git 远端：用户设备只拉取生成的 vault，不再写 vault

设备上不再需要：
  每台一份 SQLite 状态库、本地 Git clone/push、本地词表/模型处理、
  本地 owner_epoch/transfer 写入权交接、本地完整定时扫描
```

### 4.1 设备端 `s2o-agent`

职责：

- 读取本地小配置：服务器 WebDAV URL、设备 ID、凭证引用、允许的源目录、Agent 类型、时区、临时目录。
- 扫描允许目录下的原始源文件；拒绝符号链接越界、目录外路径。
- 判断文件稳定并计算 SHA256；记录上次成功上传的文件/哈希游标。
- 首次全量上传；之后只打包新增/修改文件。游标丢失时允许全量重传，由服务器按哈希幂等去重。
- 生成压缩包和 `manifest.json`，压缩格式第一版用标准 `tar.gz`（Go 标准库即可，跨平台无外部依赖）。
- WebDAV 上传流程：
  1. `PUT /<device-id>/inbox/<bundle>.tar.gz.part`
  2. 上传成功后 `MOVE` 成正式文件名，例如 `<slot>-<hash>.tar.gz`
  3. 只有服务器确认成功后更新本地游标
- 调度：平台计划任务在设备本地 12:00 和 00:00 触发；另在启动/网络恢复时检查错过的 slot 并补传。
- 无变化时可跳过上传；如需监控在线状态，可上传极小的心跳文件（非首版必须）。

### 4.2 压缩包与 manifest 草案

建议每个完成包包含：

```text
manifest.json
manifest.sha256（可选）
files/<按来源类型和相对路径组织的原始文件>
```

`manifest.json` 至少包含：

- `schema_version`
- `device_id`（agent 配置的稳定设备标识）
- `device_name` / `hostname` / `ip_address` / `ip_static`（可选；非 DHCP 时展示名为 `<hostname>-<IP>`）
- `agent`（如 `pi`、`dsh`、`extra:...`）
- `captured_at`（RFC3339，含时区或明确 offset）
- `slot`（如 `2026-12-29T12:00` / `2026-12-29T00:00`）
- `timezone`
- `full_snapshot`（首次或全量补传时为 true）
- `files[]`: `source_agent`、原始相对路径/会话键、大小、SHA256、修改时间（仅辅助，不是可信时间依据）
- 服务器解析/去重需要的最小元数据；**不要把本机绝对路径、Token、API Key 或其他无关敏感文件写入 manifest**

安全要求：

- 服务器解包必须拒绝绝对路径、`..`、符号链接和越界文件；限制解压后总大小与文件数，防止压缩炸弹。
- 原始日志可能含密钥/敏感信息：传输必须 HTTPS/VPN/mTLS；服务器磁盘和归档目录限制权限，建议磁盘加密；WebDAV 凭证可撤销并按设备隔离目录。
- 上传目录不应允许设备读取其他设备目录；服务器处理完成后可将 inbox 文件移动到原始归档并清理 inbox。

### 4.3 中心服务器职责与对现有设计的调整

中心化后，服务器成为唯一状态和知识库写入者：

- 中央 SQLite/数据库：会话、消息、来源快照、词表、人工决定、增强建议、模型预算、处理任务、Git 事务。
- 原始归档是事实来源，SQLite 和渲染结果可重建；修改解析器/脱敏规则/词表/渲染器后可从原始归档重跑历史任务。
- Git 只由服务器发布，因此当前设备端的 `transfer`、`owner_epoch`、多机竞争自动变基可以不再出现在正常设备流程中；保留 v2 管理块和来源设备信息用于溯源、灾难恢复和导出兼容。
- 设备上传快照只有每天 2 次，服务器需要根据 `captured_at`、上传批次和快照变化判断会话是否稳定/结束；不能因为“收到一次上传”就立即假设会话已结束。
- 服务器调度可以独立运行，不依赖每台设备的定时任务；设备只需要 12:00/00:00 上传。
- 模型调用、日预算、词表、脱敏规则、回填全部集中在服务器；设备端不持有模型密钥。

建议的代码组织方向（在现有仓库继续开发，避免重写）：

- 新增 `cmd/s2o-agent` 或 `s2o agent` 子命令（设备端轻量入口，依赖尽量少）。
- 新增 `cmd/s2o-server` 或 `s2o server` 子命令（中心服务器入口）。
- 复用 `internal/source`、`redact`、`render`、`knowledge`、`llm`、`store`、`gitsync` 的核心逻辑，把设备端不需要的本地状态和发布逻辑从 agent 路径剥离。
- 在迁移完成前保留现有 `cmd/s2o` 单机模式，避免破坏已有归档流程。

## 5. 下一步实施步骤（历史计划；P2–P4 已完成，当前剩余 Phase 5 见 PLAN.md）

### Phase A：确认决策与协议定稿（已完成）

1. 与用户确认第 3 节列出的 5 个待确认项。
2. 在 `design.md` 增加“中心服务器模式”章节，明确 WebDAV 目录规则、manifest schema、鉴权、归档保留、调度时区、失败重试和服务器单写入者边界。
3. 定义版本号与兼容策略：`manifest.schema_version`、bundle 文件命名、服务器如何拒绝未知版本或部分上传。

### Phase B：设备端 Agent

1. 配置解析与校验（服务器 URL、设备 ID、Token 引用、源目录白名单、时区、临时目录）。
2. 只读扫描、稳定文件判定、增量游标（本地小 JSON/哈希文件，不使用 SQLite）。
3. `tar.gz` + manifest 打包、SHA256、临时 `.part` 上传和 `MOVE` 完成。
4. 离线/超时/认证失败处理：认证失败停止并提示，网络错误保留本地包重试；错过 12:00/00:00 的补传逻辑。
5. 跨平台计划任务接入（Linux systemd/cron、macOS launchd、Windows Task Scheduler），默认不实际安装，显式命令启用。

### Phase C：服务器 WebDAV/接收与原始归档

1. 设备级鉴权（每设备独立 Token 或 mTLS），路径隔离、上传大小/配额限制。
2. 内置最小 WebDAV（PUT/HEAD/MOVE/MKCOL/必要目录操作），或适配外部 WebDAV 写入目录；确保服务器只处理完整 `.tar.gz`，忽略 `.part`。
3. 安全解包、manifest 校验、哈希去重、原始归档存储、inbox 清理/审计记录。
4. 接收失败可重试、幂等；同一 bundle 重复上传不产生重复会话或重复模型调用。

### Phase D：服务器统一加工

1. 把现有扫描/解析/稳定判断/脱敏/标题/关联/渲染流程接入上传批次，建立中央任务队列和状态。
2. 统一中央 SQLite schema 与从原始归档重建流程；人工决定、词表、预算、模型建议都只在服务器持久化。
3. 唯一知识库 Git 发布：复用现有 `internal/gitsync` 的事务、对账、受限变基/重试能力，适配“服务器唯一发布者”。
4. 服务器调度：处理上传批次、稳定判定、知识增强、回填、Git 重试；模型预算按服务器/设备的约定统计。

### Phase E：测试、文档与运维

1. 单元和集成测试（见第 6 节）。
2. 更新 `design.md`、`UC.md`、`REQ.md` 和本文件，记录新的中心模式与旧单机模式边界。
3. 提供中心服务器部署说明：目录、权限、systemd、备份、日志、WebDAV 证书与 Token 轮换。
4. 提供设备 Agent 安装说明（Linux/macOS/Windows）和首次全量/日常增量上传说明。

## 6. 测试与验收要求

建议至少覆盖：

- **Agent**：仅扫描允许目录；不读取越界路径/符号链接；文件稳定判断；增量游标；游标丢失后全量重传；`.part` 失败不留在完成目录；MOVE 后本地游标才更新；离线保留待传包并重试；认证失败不无限重试；12:00/00:00 本地时区触发与错过补传。
- **WebDAV/服务器接收**：设备隔离鉴权；非法路径/越界/符号链接/压缩炸弹拒绝；manifest 校验；重复上传幂等；半包不处理；单包大小/配额超限拒绝；HTTPS/证书配置验证（测试用本地 TLS 或隔离环境）。
- **中央加工**：从原始归档重新解析历史；原始内容修改后旧路径/锚点稳定或按规则处理；脱敏规则更新回扫；标题/词表/关联/回填集中执行；模型调用只在服务器，预算/缓存/撤权/迟到响应沿用现有测试语义。
- **Git 与恢复**：服务器单发布者提交、远端前进重试、崩溃断点恢复、不覆盖无关文件、不推送非受管路径、备份后可恢复状态。
- **兼容/迁移**：旧单机模式仍能通过现有测试；中心模式测试不依赖真实外部模型、真实生产 vault 或真实用户凭证；使用 `httptest`/本地目录/本地 bare Git/固定时钟和模拟模型。
- **跨平台**：Linux 完整测试，macOS/Windows 至少验证 agent 路径、压缩包哈希、调度安装 dry-run 和文件名/换行差异。

全量验证命令：

```bash
go test -count=1 ./...
go test -race ./...
go vet ./...
go build ./...
```

## 7. 接手提示词（可直接给中心服务器上的开发助手）

> 请先阅读 `/path/to/session2obesidian/HANDOFF.md`、`design.md`、`UC.md` 和 `PLAN.md`，确认 `git log -1` 为最新提交 `32c1902`（Phase 4.2 基线）或其后兼容版本。项目已完成中心服务器模式 P2–P4、Phase 4.2 语义标签与 Phase 5 部署/运维：设备端 `s2o-agent` 通过 WebDAV 上传 tar.gz+manifest，服务器 `s2o-server` 归档、加工并作为唯一发布者推送知识库；部署、备份和故障处理见 `deploy/README.md`。后续不要重复实现已完成协议，除非用户明确要求变更。

## 8. 交接检查清单

- [x] 源码已推送到 `main`：Phase 4.2 基线 `32c1902`（P2 `8f5bf73`、P3 `6ff005c`、P4 `7c56a86` 及后续修复）；Phase 5 部署/文档提交见 `git log`
- [x] `design.md`、`UC.md`、`REQ.md`、`PLAN.md` 在源码仓库内且已同步中心服务器模式与最新标题/命名/词表规则
- [x] 当前全量测试、竞态检测、vet、build 通过
- [x] 本文件记录了中心化目标、WebDAV 方案、12:00/00:00 调度和 Phase 5 运维入口
- [x] 中心服务器已使用 `/etc/s2o-server/config.yaml` 与独立凭证完成真实部署验证
- [x] P2–P4、Phase 4.2 与 Phase 5 已实现并验收；部署/运维文档见 `deploy/README.md`
