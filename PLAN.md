# session2obesidian 中心服务器模式开发计划

- 日期：2026-12-30（最近更新：Phase 4.2 标签行协议、Phase 5 部署与运维文档完成）
- 仓库基线：`f53e852`（`HANDOFF.md` 交接提交，代码基线 `193cc7e`；Phase 4.2 代码基线 `32c1902`，Phase 5 部署与文档提交见 `git log`）
- 工作目录：`/home/gao/session2obesidian`
- 目标：在现有单机实现基础上，增加“轻量设备 Agent + 中心服务器接收与统一加工”模式。设备只负责扫描原始日志并打包上传；中心服务器负责归档、解析、脱敏、渲染、知识关联、模型增强、回填和唯一知识库 Git 发布。

## 0. 已定稿决策

| 项目 | 决策 |
|---|---|
| 上传内容 | 上传**原始源文件 + manifest**，设备端不做解析、脱敏、渲染；服务器可基于原始归档重跑历史 |
| WebDAV | 复用本机已经部署的 **dufs**（外部 WebDAV），不自写 WebDAV 服务端 |
| 根路径 | 不要求根路径友好；继续使用 `path-prefix: /dav`，Agent 直接配置完整 inbox URL |
| 凭证与隔离 | dufs 按设备配置账号与路径权限；当前 `dev-1` 只允许 `/dev-1:rw`，后续每台设备独立账号 |
| 上传入口 | `https://s2o.codet.net/dav/<device-id>/inbox/` |
| 上传时间 | 由 agent 配置 `upload_interval_hours` 控制（默认 3 小时，必须整除 24）；错过时在下次启动/网络恢复后补传 |
| 单机模式 | 保留现有 `cmd/s2o` 单机模式与全部测试，不破坏已有流程 |
| 新入口 | 新增独立二进制：`cmd/s2o-agent`（设备端）和 `cmd/s2o-server`（中心服务器端） |
| 历史迁移 | 首版不迁移旧设备 SQLite/vault，从新上传开始；保留后续导入原始归档的扩展点 |
| 安全加固 | dufs 负责认证与路径隔离；公网 nginx 方法白名单、上传大小/配额限制等作为部署加固项，不阻塞开发 |

当前已部署基础设施（开发与联调可直接使用）：

- dufs `0.49.0`：`/usr/local/bin/dufs`，监听 `127.0.0.1:8790`
- 配置：`/etc/s2o-dufs.yaml`，serve-path `/var/lib/s2o/dav`，path-prefix `/dav`，允许 upload/delete
- systemd：`s2o-dufs.service`
- FRP：`s2o_webdav` → `s2o.codet.net`
- 设备目录：`/var/lib/s2o/dav/dev-1/inbox/`

## 1. 目标架构与数据流

```text
设备端（Linux/macOS/Windows，可选）
  s2o-agent
    ├─ 读取允许的原始源目录（pi/dsh，拒绝符号链接越界）
    ├─ 稳定判定 + SHA256 + 增量游标（小 JSON，不用 SQLite）
    ├─ 生成 tar.gz + manifest.json
    ├─ PUT 到 inbox/<bundle>.tar.gz.part
    ├─ MOVE 到 inbox/<bundle>.tar.gz
    └─ 上传成功后才推进本地游标；失败保留本地缓存重试
                    │ HTTPS
                    ▼
中心服务器
  dufs + FRP（已有）
    └─ /var/lib/s2o/dav/<device>/inbox/*.tar.gz
                    │ 扫描完整包，忽略 .part
                    ▼
  s2o-server ingest
    ├─ 校验 tar.gz / manifest / 路径安全 / 大小与数量限制
    ├─ 原始内容按 SHA256 存入 blob 归档
    ├─ 更新 raw 最新视图与 ingest 表
    ├─ 失败文件移入 quarantine 并记录审计
    └─ 生成加工任务
                    │
                    ▼
  s2o-server process
    ├─ 把设备原始文件物化为 source adapter 可扫描的根目录
    ├─ 复用 internal/app 扫描/脱敏/渲染/知识关联/增强
    ├─ 中央 SQLite 记录会话、消息、任务、幂等状态
    └─ 复用 internal/gitsync 作为唯一发布者提交/推送知识库
```

服务器只作为唯一写入者和发布者；设备不再需要每台一份 SQLite、Git clone、词表或模型密钥。

## 2. Bundle 协议 v1

### 2.1 包结构

```text
manifest.json
files/<source-id>/<相对路径>
```

- 压缩格式固定为 `tar.gz`（标准 Go `archive/tar` + `compress/gzip`）。
- `manifest.json` 放在归档根目录，编码 UTF-8，最大 1 MiB。
- `files/` 下只允许普通文件和目录。
- 文件名示例：`20261229T1200-001-<bundle_sha256前16位>.tar.gz`（`001` 为从 1 开始的 `bundle_index`；同一 run 多包共享 slot 和 run_id）。
- 上传临时名：`<正式名>.part`。

### 2.2 manifest.json v1

```json
{
  "schema_version": 1,
  "device_id": "dev-1",
  "device_name": "laptop",
  "hostname": "mac-studio",
  "ip_address": "192.168.2.10",
  "ip_static": true,
  "captured_at": "2026-12-29T12:00:05+08:00",
  "slot": "20261229T1200",
  "timezone": "Asia/Shanghai",
  "full_snapshot": false,
  "run_id": "run-20261229T120005-001",
  "bundle_index": 1,
  "bundle_count": 1,
  "sources": [
    {
      "id": "pi-main",
      "agent": "pi",
      "root_hint": "~/.pi/agent/sessions"
    }
  ],
  "files": [
    {
      "path": "files/pi-main/--home-gao-project--/abc.jsonl",
      "source_id": "pi-main",
      "agent": "pi",
      "relative_path": "--home-gao-project--/abc.jsonl",
      "size": 12345,
      "sha256": "64位十六进制",
      "mtime": "2026-12-29T11:59:00+08:00"
    }
  ],
  "deleted": []
}
```

字段规则：

- `schema_version` 固定 `1`；未知版本拒绝并保留在 inbox/quarantine 等待人工处理。
- `device_id` 只允许小写字母、数字、连字符，长度 1–64；必须与上传目录中的设备 ID 一致。
- `slot` 格式 `YYYYMMDDTHHMM`，只允许整点（分钟为 `00`）；具体间隔由 agent 配置 `upload_interval_hours` 控制。
- `captured_at`、`mtime` 使用 RFC3339 带 offset。
- `files[].path` 必须等于 `files/<source_id>/<relative_path>`。
- `relative_path` 不接受绝对路径、盘符、空段、`.`、`..`、反斜杠、NUL。
- `files[]` 中的文件必须与归档内实际条目一一对应，不允许遗漏或多余条目。
- `run_id` 标识一次 agent run；同一 run 拆分的多包共享 `run_id`，`bundle_index` 从 1 开始、`bundle_count` 为本 run 总包数；服务器按 `(device_id, bundle_sha256)` 幂等处理每一包，不要求多包原子到达。
- `deleted` 首版只记录但不删除服务器归档，避免误删；后续按策略启用。
- 不写入本机绝对路径（`root_hint` 可为空或仅作展示）、Token、API Key 或无关文件。

### 2.3 大小与安全限制（可配置默认值）

| 限制 | 默认值 |
|---|---|
| 单包压缩后大小 | 32 MiB |
| 单包解压后总大小 | 1 GiB |
| 单文件解压后大小 | 256 MiB |
| 单包文件数 | 50,000 |
| manifest.json | 1 MiB |
| 单次扫描最大包数 | 可配置 |

多包与增量规则：

- Agent 每个 bundle 压缩后不超过 32 MiB；一次扫描的改动总量超过单包上限时，按文件粒度拆分为多个 bundle（同一 `run_id`、递增 `bundle_index`，各自独立上传并幂等入库）。
- 单个文件本身超过协议 `max_file_bytes`（256 MiB）或单文件打包后仍无法放入 32 MiB 包时，本轮失败并保留未上传文件/游标，不静默截断。
- 本地游标为小 JSON（`state.json`）：记录 `device_id`、`full_snapshot_done`、`last_mode`、`last_slot`、`last_checked_slot`、`last_full_at`、`last_upload_at`、`files[source][relative_path]`（size/mtime/sha256/uploaded_at/slot/run_id/mode）以及 `pending[]` 待上传缓存包。
- 仅当文件 size、mtime、sha256 均与游标一致时跳过（只改 mtime 也跳过）；每个 bundle 只有在其 MOVE 成功后，才推进该包内文件的游标；上传失败或崩溃时保留 `pending` 缓存包和原游标重试，不重复打包/不误推进。
- 游标损坏时移到 `.corrupt-<UTC>` 备份并从全量重新开始；schema 不支持或 device_id 不匹配时拒绝覆盖，直接报错。

解包必须拒绝：

- 绝对路径、`..`、`\`、NUL、设备文件、硬链接、符号链接；
- 超限文件、超限文件数、超限总大小（防压缩炸弹）；
- 归档根目录之外的条目；
- manifest 未列出或哈希不匹配的文件；
- 解压过程中任何读写失败。

### 2.4 原子性与幂等

- Agent 只通过 `PUT .part` → `MOVE` 为正式名完成上传。
- 服务器只扫描 `*.tar.gz`，忽略所有 `.part`、隐藏临时文件。
- 幂等键：`(device_id, bundle_sha256)`；同一 bundle 重复上传直接标记已处理，不重复解压入库。
- 原始文件按内容 `SHA256` 去重存储；相同内容不同批次不重复占空间。
- 处理失败可重试；失败包移到 quarantine 并保留错误原因，不删除 inbox 中原始文件除非归档成功。
- ingest 归档成功后再删除 inbox 源文件；中途崩溃靠幂等重跑恢复。

## 3. 代码模块规划

原则：在现有仓库上增量开发，复用既有核心包，不重写单机流程。

### 3.1 新增 `internal/bundle`

职责：

- manifest/tar.gz 数据结构和严格校验；
- `Pack`：把文件列表打成 tar.gz 并返回 manifest、bundle SHA256、文件名；
- `UnpackSafe`：按限制安全解包到临时目录并返回校验后的文件清单；
- 路径规范化与拒绝规则；
- 名称生成、slot 解析、schema 版本检查。

建议接口（实现时按需细化）：

```go
type Manifest struct { ... }
type FileEntry struct { ... }
func Build(deviceID, slot, timezone string, capturedAt time.Time, full bool, sources []Source, files []InputFile, out io.Writer) (Manifest, string, error)
func ValidateManifest(m *Manifest, limits Limits) error
func UnpackSafe(r io.Reader, dst string, maxLimits Limits) (Unpacked, error)
```

测试重点：正常打包/解包、manifest 不一致、路径穿越、符号链接、压缩炸弹、超限、未知 schema、损坏 gzip、空文件/无文件包。

### 3.2 新增 `internal/agent`

职责：

- 轻量 YAML 配置解析、校验与路径展开；
- 源目录只读扫描与稳定判定；
- 增量游标（本地 JSON，不使用 SQLite）：记录 `device_id`、已上传的 source/file/size/mtime/sha256、上次成功 slot；
- 生成 bundle 并缓存待上传包；
- WebDAV 客户端：HTTPS Basic 认证、PUT `.part`、MOVE 到正式名、超时、重试与错误分类；
- slot 调度：本地时区判断当前应处理的 3 小时 slot，启动时补传错过 slot；
- 本地状态只在 MOVE 成功后提交；游标损坏或缺失时执行全量上传；
- 不上传任何符号链接目标或允许目录之外的文件。

Agent 配置草案：

```yaml
schema: 1
device_id: dev-1
device_name: laptop
timezone: Asia/Shanghai
webdav_url: https://s2o.codet.net/dav/dev-1/inbox/
username: dev-1
token_env: S2O_WEBDAV_TOKEN      # 或 token_file，二选一
state_file: ~/.local/state/s2o-agent/state.json
cache_dir: ~/.local/state/s2o-agent/bundles
sources:
  - id: pi-main
    agent: pi
    root: ~/.pi/agent/sessions
  - id: dsh-main
    agent: dsh
    root: ~/.dsh
```

行为：

- 文件读取时大小/mtime 变化则视为不稳定，跳过到下一轮；
- 只打包新增/修改文件；首次或无游标时 `full_snapshot: true` 全量打包；
- 一次 bundle 只包含本次发现的改动；无改动时可跳过上传（记录 slot 已检查）；
- HTTP 401/403：停止并返回明确认证错误，不无限重试；
- 网络错误/5xx/429：保留缓存 bundle，指数退避重试；`MOVE` 响应丢失时重传由服务器幂等去重；
- 支持 `--dry-run` 只打印计划不上传，`--full` 强制全量，`--now` 用于测试和补传模拟。

### 3.3 新增 `cmd/s2o-agent`

命令草案：

```bash
s2o-agent config-check --config <path> [--json]
s2o-agent run --config <path> [--dry-run] [--full] [--now RFC3339] [--json]
s2o-agent schedule status --config <path> [--json]
s2o-agent schedule install --config <path> [--apply] [--json]
s2o-agent schedule uninstall --config <path> [--apply] [--json]
```

- `schedule install` 默认 dry-run，只有 `--apply` 才写系统计划任务；Linux 写 systemd user timer（可补 cron 兼容），macOS launchd，Windows Task Scheduler，均可 dry-run 验证生成的调度内容。
- 第一版优先实现 Linux systemd user timer 并保留平台接口与测试。

### 3.4 新增 `internal/ingest`

职责：

- 扫描 `/var/lib/s2o/dav/<device>/inbox/` 中完整 `*.tar.gz`；
- 校验设备目录、manifest、bundle 哈希与安全限制；
- 解压到临时目录 → 校验 → 内容入 blob 归档 → 更新 raw 最新视图；
- 记录 ingest 批次、文件、任务；重复上传幂等；
- 成功后清理 inbox 文件；失败移入 quarantine 并记录错误；
- 归档目录权限限制为 `s2o:s2o`、目录 `0750`、文件 `0640`/`0600`。

服务器目录规划（默认，可配置）：

```text
/var/lib/s2o/
  dav/<device>/inbox/              # dufs 写入，仅接收完整包
  archive/
    bundles/<device>/<bundle_sha>.tar.gz   # 原始包审计保留（可配置保留期）
    blobs/<sha前2位>/<sha256>              # 按内容去重原始文件
  quarantine/<device>/<文件>                 # 校验失败的包
  work/<device>/<source-id>/...             # 物化给 source adapter 的视图
  state.db                                   # 中央 SQLite
  vault/                                     # 中央知识库 Git 克隆
```

### 3.5 中央数据库增量（`internal/store/center.go` 或迁移扩展）

在现有 SQLite 上新增表，避免破坏原表：

- `ingest_batches`：`id`、`device_id`、`bundle_sha256`、`slot`、`captured_at`、`status`、`archive_path`、`manifest_json`、`error`、`received_at`、`processed_at`，唯一约束 `(device_id, bundle_sha256)`。
- `raw_files`：`id`、`device_id`、`source_id`、`agent`、`relative_path`、`sha256`、`size`、`latest_batch_id`、`updated_at`，唯一 `(device_id, source_id, relative_path)`。
- `raw_blobs`（可选）：`sha256`、`size`、`path`、`created_at`，唯一 `sha256`。
- `process_jobs`：`id`、`kind`、`device_id`、`batch_id`、`status`、`attempts`、`next_retry_at`、`error`、`created_at`、`updated_at`，唯一 `(kind, batch_id)`。
- `devices`：`device_id`、`device_name`、`last_seen_at`、`last_slot`、`last_bundle_sha256`。

### 3.6 新增 `internal/center`（服务器编排）

职责：

- 打开中央 SQLite、归档目录、工作目录和现有 `app.App`；
- 读取 ingest 生成的最新原始文件视图，按 `(device_id, source_id)` 物化到 `work/<device>/<source-id>/`；
- 把上传来源接入现有扫描流程：
  - 新 source roots 通过 `source.ExtraRoots` 交给 Pi/DSH adapter；
  - 保留现有 `internal/app` 的脱敏、标题、知识关联、渲染、增强、回填、Git 发布逻辑；
  - 如需扩展，只新增服务器模式入口/方法，不改变单机 `cmd/s2o` 调用语义；
- 上传快照的稳定判断：记录 `captured_at` 与上次快照哈希，不因收到单次上传就误判会话结束；沿用/扩展现有 scheduled activity 门控；
- 任务处理：`process_jobs` 串行执行，失败重试上限与退避，状态持久化；
- 唯一发布者：复用 `internal/gitsync` 的受限暂存、对账、重试和崩溃恢复；服务器模式下不需要设备端 `transfer`/`owner_epoch` 竞争；
- 模型、日预算、词表、脱敏规则、人工决定全部只存在服务器。

### 3.7 新增 `cmd/s2o-server`

命令草案：

```bash
s2o-server config-check --config <path> [--json]
s2o-server ingest --config <path> [--once] [--device dev-1] [--json]
s2o-server process --config <path> [--once] [--batch <id>] [--json]
s2o-server run --config <path> [--once] [--json]
s2o-server status --config <path> [--json]
s2o-server retitle --config <path> --device <device-id> --session <session-id> [--json]
```

- `ingest --once`：扫描一次 inbox 并归档，适合 systemd timer 或测试；
- `process --once`：处理所有待处理任务（扫描物化来源、解析、渲染、Git 发布）；
- `run --once`：先 ingest 再 process；`run` 无 `--once` 时按配置间隔轮询，供 `s2o-server.service` 常驻；
- 默认所有命令输出 JSON 可机读摘要，敏感字段脱敏，日志不输出 Token。

服务器配置草案（独立于单机 `config.yaml`，避免破坏旧配置）：

```yaml
schema: 1
device_id: center
# 可省略；非 DHCP 默认 <hostname>-<完整IPv4>，DHCP 默认 <hostname>-<IPv4前三段>
# 例如静态 IP：lxd-ubu2204-192.168.2.97；DHCP：lxd-ubu2204-192.168.2
device_name: lxd-ubu2204-192.168.2
timezone: Asia/Shanghai
state_db: /var/lib/s2o/state.db
serve_root: /var/lib/s2o/dav
archive_dir: /var/lib/s2o/archive
quarantine_dir: /var/lib/s2o/quarantine
work_dir: /var/lib/s2o/work
vault_repo: /var/lib/s2o/vault
raw_sessions_dir: raw-sessions
vocab_path: /var/lib/s2o/vocab.md
redact_rules_path: /var/lib/s2o/redact-rules.yaml
sources_roots: []
projects: []
git: {}
limits:
  max_bundle_bytes: 33554432
  max_unpacked_bytes: 1073741824
  max_file_bytes: 268435456
  max_files: 50000
```

服务器模式需要的 `config.Config` 字段（apps 的 project、git、title_model、enhancement 等）通过中心配置映射/复用；实现时优先复用现有 `config.Config`，新增 `CenterConfig` 包装。

## 4. 分阶段实施与验收

### Phase 1：协议与安全打包（先做）

1. 新建 `internal/bundle`：manifest 类型、`Pack`、`UnpackSafe`、路径校验、限制、哈希、命名。
2. 完整单元测试：正常包、增量包、空包、manifest 不一致、绝对路径、`..`、反斜杠、符号链接、硬链接、设备文件、超限、压缩炸弹、损坏 gzip、重复文件、未知 schema。
3. 验收：`go test ./internal/bundle`、`go vet ./...` 通过。

### Phase 2：设备端 Agent（已完成 2026-12-29）

1. [x] `internal/agent/config.go`、`scan.go`、`state.go`、`agent.go`、`upload.go`、`slot.go`；跨平台调度接口在 `internal/platform/schedule.go`（`TaskArgs` 支持 `run`）。
2. [x] `cmd/s2o-agent` 命令与 JSON 输出：`config-check`、`run`、`schedule status|install|uninstall`、`version`；支持 `--dry-run`、`--full`、`--force`、`--now`。
3. [x] fake WebDAV 测试 PUT→MOVE、认证失败不重试、网络重试、MOVE 成功后才更新游标、增量/全量、同 slot 跳过、多 bundle 拆分、单文件超限失败、游标损坏/丢失全量重传、无变化跳过、`--dry-run` 不写状态、不读取符号链接越界；跨平台交叉编译已验证 Linux/macOS/Windows。
4. [x] 验收：`go test ./internal/agent ./internal/bundle ./internal/platform`、`go test -race ...`、`go vet ./...`、三平台 `GOOS` 构建通过；生成包能被 `internal/bundle` 解包校验。

### Phase 3：服务器接收与原始归档（已完成 2026-12-29）

1. [x] 新增 `internal/ingest`、store 表/方法、`cmd/s2o-server ingest`。
2. [x] 扫描 inbox（忽略 `.part`）、安全解包、blob 归档、最新视图、幂等、重复上传、失败 quarantine、inbox 清理、审计记录。
3. [x] 测试：设备隔离路径校验、非法 manifest/路径/炸弹拒绝、重复上传不重复入库、半包忽略、配额/大小超限、归档失败不删 inbox、崩溃重跑幂等（`internal/ingest/ingest_test.go`、`internal/store/center_test.go`、`cmd/s2o-server/main_test.go`）。
4. [x] 验收：用 Agent 真实生成的 tar.gz（20 文件，sha256 `389cab08...`）在本地 inbox 完成端到端 ingest，归档 20 文件/20 blobs/1 pending job，quarantine 0。

### Phase 4：中央加工与 Git 发布（已完成 2026-12-29）

#### 设备命名规则（补充）

- manifest v1 增加可选 `ip_address`（IPv4）和 `ip_static`；`ip_static: true` 时必须提供合法 `ip_address`。
- 设备展示名优先取 `hostname`：IP 为非 DHCP（静态）时拼成 `<hostname>-<完整IPv4>`；DHCP 时拼成 `<hostname>-<IPv4前三段>`（不展示会变化的第四段）；没有可用 IPv4 时只用 hostname；没有 `hostname` 时回退 `device_name` / `device_id`。
- 中心服务器 `device_name` 可省略，默认使用当前主机同样规则生成的名称（Linux/macOS/Windows 由 Go 实现检测路由/DHCP 状态）。
- 展示名用于 vault `raw-sessions/<设备展示名>/` 目录及设备列表，不再使用 `center-server` 这类无关名称。

1. [x] `internal/center` 物化 raw 视图并接入现有 `app` 扫描/解析/脱敏/渲染/知识关联流程。
2. [x] 建立 `process_jobs` 队列、失败重试、状态查询。
3. [x] 复用 `internal/gitsync` 完成服务器唯一发布者提交/推送/对账/恢复。
4. [x] 接入标题/增强/回填/预算/人工决定服务器存储；保持 LLM 未配置时完全离线；`sources_roots: []` 等空映射/空列表配置兼容。
5. [x] 测试：从原始归档重建历史、脱敏规则更新回扫、重复批次幂等、坏包不进入加工、Git 远端前进重试/崩溃恢复、不覆盖无关文件、标题/增强/预算/人工决定持久化、旧单机测试全部通过；CLI `run --once --json` 验收覆盖。
6. [x] 验收：上传一个 bundle 后 `s2o-server run --once` 能生成/更新 vault 笔记，并可在本地 bare Git 远端看到提交。
7. [x] 真实部署验收（2026-12-29）：在本机中心服务器处理真实 bundle 并成功推送 `raw-sessions/<设备展示名>/` 新笔记到 `github.com/flyhigao/obsidian_1` `main`；同时修复旧 vault 无管理块远端笔记与未跟踪旧项目页的迁移兼容问题并补回归测试。
8. [x] 设备命名：Agent 采集 `hostname`/`ip_address`/`ip_static`，静态 IP 展示 `<hostname>-<完整IPv4>`，DHCP 展示 `<hostname>-<IPv4前三段>`；中心服务器默认名称自动生成并迁移原 `center-server` 路径。

### Phase 4.1：标题、命名与词表修复（已完成 2026-12-29）

1. [x] 标题输入改为 user 消息前 10 条 + 后 10 条（不超过 20 条全部；跳过重复正文与 assistant；单条最多 200 字符，总长最多 4500 字符），修复长会话标题被工具输出/URL 淹没的问题。
2. [x] DeepSeek 标题请求发送 `thinking: {"type":"disabled"}`，保持 `max_tokens=128`，修复 reasoning token 耗尽输出导致空标题；非 DeepSeek 端点不改变请求。
3. [x] 新增 `s2o retitle --config ... --session ...` 与 `s2o-server retitle --config ... --device ... --session ...`，重生成标题但不改变 raw 路径/锚点；`s2o-server` 已对 14 个真实会话重生成并同步推送 vault。
4. [x] 词表 `data-sync` 移除 `同步`/`sync` 别名，当前版本 2，修复 JSON `"sync": false` 误触发知识标签；相关测试通过。
5. [x] 全量 `go test ./...`、竞态/构建验证按需复跑；标题/命名/词表/标签相关提交 `703bde7`、`40baa43`、`32ba2a9`、`b51e81e`、`6422aba`、`32c1902`；Phase 5 最新全量 `go test -count=1 ./...`、`go test -race -count=1 ./...`、`go vet ./...`、`go build ./...` 均通过。

### Phase 4.2：外部技术/主题库与语义标签（已完成 2026-12-29）

目标：把标签从旧词表正文字面匹配改为“外部受控技术/主题库 + 模型按证据抽取 + 本地缓存与可追溯校验”，输出仍写入每篇会话 raw note 的 frontmatter `tags`。

- 外部库来源：
  - `east-interactive/technology-taxonomy` 指定 release（默认 `2026.10.7`），读取 `taxonomy_version`、`technologies[].canonical_id/name/aliases/description/popularity`；
  - `github/explore` 指定 commit（默认 `661c2d841f651967517a0908bbcd8beef67230ca`）的 tarball，解析 `topics/*/index.md` frontmatter 的 `topic/display_name/short_description/aliases`；
  - 同名/别名冲突合并到已有 taxonomy 条目并追加别名（例如 GitHub topic 合并进 taxonomy 技术，不重复建标签）；无法合并的 topic 为独立条目；标签前缀为 `技术/<规范名>` 与 `主题/<规范名>`，名称冲突时加 canonical id 哈希短后缀；
  - 规范化键特殊处理 `C#`/`C++`/`.NET`/`F#`/`ASP.NET`/`Node.js`/`Objective-C`，避免 `C`/`C#`/`C++` 因去标点合并成同一实体。
- 持久化（`internal/store` 迁移，schema version 6）：`tech_taxonomy`（条目、source、canonical_id、别名、tag、版本等）、`session_tech_tags`（按会话保存 canonical_id、name、tag、source、category、role、action、evidence、evidence_refs_json、confidence）、`session_tag_state`（source_hash、taxonomy_version、prompt_version、model、status、error）、`tag_generation_cache`（按 chunk/final 输入缓存原始模型输出）。同步替换 taxonomy 在一个事务内完成但保留 `source=model-extension` 的机器学习条目；生成失败只写 `status=error`，保留旧标签。
- 抽取流程（`internal/taxonomy`、`internal/tagging`，符合“语义抽取 + 证据校验 + 最终筛选”方案，不做关键词候选预选）：
  - 会话消息按 `max_chunk_runes` 分块，每块 prompt 让模型用简单文本行自由抽取实际工作对象（每行 `TAG|name|kind|role|action|confidence|message_id|quote`；不用 JSON），`role` 为 primary/supporting，`action` 为 develop/configure/deploy/debug/design/migrate/operate/test/other；
  - 分块结果再做一次最终筛选：模型看到标题、用户目标摘录和带证据候选，以简单行 `FINAL|canonical_id|role|action|confidence|message_id|quote` 输出，只能从候选中选择 `canonical_id`，删除仅提及、比较、背景或过泛标签，按 `max_primary_tags`（默认 5）+ `max_supporting_tags`（默认 3）限额；
  - 证据校验：`evidence` 必须含当前 chunk 内真实 message_id，`quote` 必须是该消息原文去空白小写后的连续子串（<=120 字符）；`mention`/`compare`/`background` 动作与低于 `min_confidence` 的标签丢弃；同 canonical_id 合并并保留去重证据；
  - 映射外部库：按名称/显示名/别名/tag 解析，优先级 technology-taxonomy > github-explore > model-extension；未知技术自动建立 `ext:tech:<sha12>`/`ext:topic:<sha12>` 的 `model-extension` 条目并持久化（`技术/<Name>` 或 `主题/<Name>`）；
  - 缓存：chunk 命中键包含 prompt/taxonomy/model 版本与 chunk 文本；final 命中键还包含标题、用户目标和候选；显式 rebuild 也优先用缓存；
  - 行格式纠错：模型没有输出合法 `TAG|` / `FINAL|` 文本行时同一请求最多自动重试两次（附加解析错误，chunk/final 输出上限分别 1800/2400 tokens）；行格式不使用 JSON，quote 可包含双引号和竖线，避免本地小模型因原文引号转义/截断导致整会话失败；
  - `session_tag_state` 与当前 source_hash、taxonomy_version、prompt_version、model 不一致时判定需要重新生成，重复扫描幂等。
- 渲染与扫描集成：
  - `render.RenderRawNote` 的 `Tags` 非 nil 时直接用其写 frontmatter `tags`（去重、trim，空切片保持空，不回退旧 matches）；`tags` 为 nil 时保留旧 matches 行为；`tech_stack`/`topics` 仍由既有概念匹配投影；
  - `app.renderSessionContent` 从 `session_tech_tags` 读取标签；taxonomy 开启或存在标签时写 `tags`；
  - `scan` 对新会话和标签过期的既有会话生成标签后渲染；`scan` 结果统计 `tags_generated/tags_failed/tag_llm_calls/tag_cache_hits`；标签失败不阻塞会话归档/渲染，旧标签保留；`scan --preview` 不调用模型；
  - 既有会话 fast-path 条件加入标签是否需要更新，标签过期时走完整更新流程（先保存新消息再生成标签再渲染）。
- 配置（`title_model` 同构字段，可覆盖 fallback 标题模型）：`taxonomy.enabled`（默认 false）、`tech_taxonomy_release`、`tech_taxonomy_url`、`github_explore_ref`、`github_explore_url`、`base_url`、`model`、`api_key`/`api_key_env`、`timeout_seconds`、`tls_insecure_skip_verify`、`chat_template_kwargs`、`prompt_version`（默认 `tags-v4`）、`max_chunk_runes`（默认 12000）、`max_primary_tags`（默认 5）、`max_supporting_tags`（默认 3）、`min_confidence`（默认 0.6）。`taxonomy` 未配置模型时继承 `title_model`；启用时校验模型配置。
- CLI：
  - `s2o-server taxonomy sync --config <path> [--json]`：下载并原子替换外部库；
  - `s2o-server tags rebuild --config <path> (--all | --session <id>) [--json]`：对指定会话/全部会话强制重生成标签并重渲染 raw note/项目页（强制模式仍复用 chunk 缓存）。
- 验证：
  - [x] `internal/taxonomy` 单测：合并、别名、C/C#/C++ 区分、topic 标签、HTTP sync。
  - [x] `internal/tagging` 单测：自由抽取/最终筛选、证据 message_id 与 quote 校验、role/action/confidence、extension 落盘、缓存命中、跳过、失败保留旧标签、长消息分块、行格式纠错重试。
  - [x] `internal/render` 单测：显式 Tags 覆盖旧 match tags，空切片不回退，nil 保留旧行为。
  - [x] 真实网络同步验证（2026-12-29）：taxonomy `2026.10.7` 1467 项 + GitHub topics 1286 项，合并 179 项，存储 2500 项；版本 `tech:2026.10.7+topics:661c2d84+ce0a88e8ec70`；1 条 `qiskit` frontmatter 重复键告警被跳过。
  - [x] 真实模型标签回填与生产配置启用（2026-12-29）：`/etc/s2o-server/config.yaml` 已启用 `taxonomy.enabled: true`（备份 `/etc/s2o-server/config.yaml.pre-taxonomy.bak`）；新流程 `tags rebuild --all` 首次 3 个会话因模型返回非严格 JSON 失败，加入重试与更大输出预算后复跑 14/14 成功、0 failed；生产 `session_tech_tags` 已写入 role/action/evidence_refs。2026-12-30 针对本地模型 JSON 引号易出错，输出协议升级为 `tags-v4` 简单文本行（`TAG|...` / `FINAL|...`，无 JSON 转义），并修复模型给 quote 外层加双引号导致证据被丢弃的问题；第二次全量重建（备份 `rebuild-20261230-014239`）`tags-v4` 14/14 成功、0 failed、共 35 条标签，session 7 恢复 2 条标签，vault 已自动提交并推送。

### Phase 5：调度、部署文档与全量回归（2026-12-30 完成）

1. [x] `s2o-server.service`（常驻 `s2o-server run --config /etc/s2o-server/config.yaml --interval 30s`，`s2o` 用户）已安装到 `/etc/systemd/system/s2o-server.service`、启用并运行；`s2o-dufs.service` 仅监听 `127.0.0.1:8790`。配置/数据目录权限、`/var/lib/s2o/.ssh` 与 `s2o` 用户 Git SSH 已配置并验证。
2. [x] 设备 Agent 计划任务安装/卸载（默认 dry-run，`schedule install/uninstall --apply`）已实现并在 `deploy/README.md` 写明 Linux systemd user timer、macOS LaunchAgents、Windows Task Scheduler 步骤。
3. [x] 更新 `design.md` 中心服务器章节、`UC.md` 阶段实现与用例、`HANDOFF.md` 状态、`PLAN.md` 勾选进度。
4. [x] 运维说明已落盘 `deploy/README.md` 与 `scripts/backup-center.sh`：目录权限、在线 SQLite + archive + vault 备份（dry-run/保留期/校验/恢复）、日志、quarantine 处理、配额/保留策略、Token/API Key/SSH 轮换；公网 nginx 配置 `deploy/nginx/s2o-webdav.conf` 仅放行 `GET/HEAD/OPTIONS/PUT/MOVE`（实测无凭证到达 dufs 返回 401，DELETE 返回 405），frpc `s2o_webdav` 已从 `8790` 改到 nginx:80。
5. [x] 全量验收命令（2026-12-30）：

```bash
go test -count=1 ./...      # PASS
go test -race -count=1 ./... # PASS
go vet ./...                # PASS
go build ./...              # PASS
```

## 5. 首轮开发顺序（按文件落地）

1. `internal/bundle/manifest.go`、`pack.go`、`unpack.go`、`bundle_test.go`
2. `internal/agent/config.go`、`state.go`、`scan.go`、`pack.go`、`upload.go`、`slot.go`、`agent_test.go`
3. `cmd/s2o-agent/main.go`
4. `internal/store/center.go`（迁移与 ingest/raw/job 表方法）
5. `internal/ingest/ingest.go`、`ingest_test.go`
6. `internal/center/center.go`、`center_test.go`
7. `cmd/s2o-server/main.go`
8. 系统集成测试与文档

## 6. 非目标与默认边界

- 首版不实现内置 WebDAV 服务器，不改变 dufs/FRP 部署。
- 首版不自动为设备创建 dufs 账号；新增设备时由管理员在 `/etc/s2o-dufs.yaml` 添加独立账号并同步 Agent 配置。
- 首版不迁移旧单机 SQLite/vault；后续可加“导入已有原始归档”工具。
- 首版不把删除操作同步为服务器删除；`deleted` 仅记录。
- 不在仓库或日志中保存真实 Token、API Key 或真实会话内容；设备 Token 通过环境变量或 0600 权限文件引用。
- 不打破现有 `cmd/s2o` 的任何命令和测试。
