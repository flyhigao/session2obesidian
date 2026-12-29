# session2obesidian 中心服务器开发交接

- 交接日期：2026-12-29
- 目标：把下一步开发迁移到常开的中心服务器，改为“设备轻量采集上传 + 服务器统一加工”的架构。
- 本文件不包含任何 API Key、Git Token、WebDAV Token 或真实会话内容。新环境请重新生成凭证。

## 最新进展（2026-12-29）

- P2 设备端 Agent 已完成并提交：`8f5bf73 feat: add cross-platform device agent and bundle protocol`（Linux/macOS/Windows 交叉编译通过）。
- P3 服务器接收与原始归档已完成并提交：`6ff005c feat: implement center server ingest and raw archive (P3)`。
- P4 中央加工与 Git 发布已完成并实测（代码提交见 `git log`；P3 基线 `6ff005c`）：
  - `internal/center/`：物化 raw 视图、`process_jobs` 队列/重试、调用现有 `app` 扫描/脱敏/渲染/知识关联、`gitsync` 提交推送与远端对账恢复。
  - `internal/store/queue.go` 及中心存储方法：标题、增强、预算、人工决定、回填 run 持久化。
  - 配置兼容 `sources_roots: []`，LLM 未配置时完全离线。
  - 真实部署验收：中心服务器配置 `/etc/s2o-server/config.yaml`，处理来自 `dev-1` 的真实 bundle（20 文件，sha256 `389cab08...`），生成 14 个新 session 笔记到 `/var/lib/s2o/vault/raw-sessions/<设备展示名>/`，成功推送到 `github.com/flyhigao/obsidian_1` `main`（commit `ef95bb6`，随后清理临时项目页 `91c0d3b`）；`s2o-server status --json` 显示 batch `processed`、job `succeeded`、20 raw files/blobs，再次 `run --once` 无重复处理。
- 设备命名规则：agent bundle manifest 采集 `hostname`、`ip_address`、`ip_static`；非 DHCP 地址时设备展示名为 `<hostname>-<IP>`（如 `lxd-ubu2204-192.168.2.97`），DHCP 地址只用 hostname；中心配置可省略 `device_name` 自动生成。已迁移原 `raw-sessions/center-server/` 笔记与数据库路径。
  - 实测发现并修复两个旧 vault 迁移兼容问题：`validateRemoteState` 不再因远端旧版无管理块 raw 笔记阻塞推送；`RebuildProjectNote` 遇到未由当前 state DB 管理的旧项目页时保留而不覆盖（均补回归测试）。
  - 验证通过：`go test -count=1 ./...`、`go vet ./...`、`go build ./...`。
- 下一步按 `PLAN.md` 进入 Phase 5：调度/部署文档、运维说明与全量回归（含 `go test -race ./...`）。

## 1. 源码仓库与基线

- 仓库：`https://github.com/flyhigao/session2obesidian.git`（SSH：`git@github.com:flyhigao/session2obesidian.git`）
- 分支：`main`
- 当前基线提交：P3 `6ff005c`；P4 改动已提交到 `main`（见 `git log`）
- Go 模块：`github.com/flyhigao/session2obesidian`
- Go 版本：`go 1.25.5`
- 本地原工作目录：`/home/gao/agent/session2obesidian`（仅作记录，新开发在中心服务器重新克隆）

推荐在中心服务器执行：

```bash
git clone https://github.com/flyhigao/session2obesidian.git
cd session2obesidian
git checkout main
git log -1 --oneline   # 应为 193cc7e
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
- `design.md`：当前完整设计说明，重点是 §3 身份与恢复、§4 知识关联与可选模型、§6 Git 发布协议、§7 实施顺序
- `UC.md`：用例与验收场景 A01–A26

## 2. 已有实现概览（中心化重构前）

当前版本是**每台设备独立运行完整客户端**的架构，已完成 P0 与 P1 阶段 1–4 的代码和隔离测试：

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

以下内容在现有实现中**尚未真实启用或验证**，只是代码和隔离测试通过：

- 未安装/启用真实每日本地定时任务
- 未连接真实外部 LLM 或发送真实会话
- 未在真实两台机器之间做 knowledge vault 交接
- 未在 macOS/Windows 实机验证；现有测试主要在 Linux
- 未把现有本机 `~/.config/s2o/config.yaml`、SQLite 或 vault 数据提交到源码仓库

不要把原设备的配置文件、数据库、Git 凭证直接复制进新仓库。中心服务器应使用新生成的配置和凭证（推荐环境变量或仅本机权限文件）。

## 3. 已确认方向与待确认决策

用户已明确的新方向：

1. 只在一台中心服务器上部署后期加工逻辑和状态库，避免十几台不同系统的设备都部署 SQLite、Git、解析、脱敏和模型处理。
2. 设备端使用自己写的小程序，把本地 dump 出来的会话压缩后上传到中心服务器。
3. 使用 WebDAV 协议传送文件是可选方案（用户询问是否可行，设计上推荐采用）。
4. 不需要每几分钟更新，每天 **12:00 和 24:00（次日 00:00）** 更新一次即可。

推荐方案（待接手开发时结合用户确认落地）：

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

## 5. 下一步实施步骤（建议顺序）

### Phase A：确认决策与协议定稿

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

> 请先阅读 `/path/to/session2obesidian/HANDOFF.md`、`design.md`、`UC.md` 和 `REQ.md`，确认 `git log -1` 为基线提交 `193cc7e` 或其后兼容版本。当前任务是把 session2obesidian 扩展为“轻量设备 Agent + 中心服务器统一加工”架构：设备端自行将本地 dump 的原始会话压缩后通过 WebDAV 上传，每天设备本地 12:00 和次日 00:00 上传并支持离线补传；服务器负责原始归档、SQLite、解析、脱敏、渲染、知识关联、模型增强、回填和唯一知识库 Git 发布。先向用户确认上传原始文件还是预脱敏内容、设备时区、内置 WebDAV 还是外部 WebDAV、是否保留单机模式以及历史数据迁移策略，再按 HANDOFF 的 Phase A–E 分步实现并补齐测试。

## 8. 交接检查清单

- [x] 源码已推送到 `main`：`193cc7e`
- [x] `design.md`、`UC.md`、`REQ.md` 在源码仓库内
- [x] 当前全量测试、竞态检测、vet、build 通过
- [x] 本文件记录了中心化目标、WebDAV 方案、12:00/00:00 调度、待确认项和下一步任务
- [ ] 新中心服务器上重新生成配置与凭证（不要复制旧机密钥）
- [ ] 用户确认第 3 节的待确认决策后再开始中心模式编码
