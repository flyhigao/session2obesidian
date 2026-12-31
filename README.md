# Session2Obsidian（s2o）

Session2Obsidian 是一套面向 AI Coding Session 的采集、清洗、归档与 Obsidian 知识库同步工具。

它从 Pi / DSH 等本地 Agent 会话中提取用户与助手的纯文本对话，剔除 thinking、tool call、tool result 等中间过程，经过敏感信息脱敏、标题生成、语义标签与技术/主题归类后，渲染为带 YAML Frontmatter、双向链接和稳定锚点的 Markdown 笔记，并安全发布到 Git 管理的 Obsidian Vault。

推荐架构为「设备轻量采集 + 中心统一加工」：

```text
设备端（Linux / macOS / Windows）
  Pi / DSH sessions
        │
        ▼
  s2o-agent
  扫描稳定文件 → 打包 tar.gz + manifest
  WebDAV PUT .part → MOVE 原子发布
        │ HTTPS
        ▼
中心服务器
  frps → nginx → dufs inbox
        │
        ▼
  s2o-server
  ingest：校验 / 去重 / SHA256 归档 / 隔离失败包 / 入队
  process：物化 raw 视图 → 脱敏 → 渲染 → 知识/标签/标题 → Git 发布
        │
        ▼
  Obsidian Vault（Git 仓库）
  raw-sessions/、项目页、知识关联与标签
```

单机模式仍保留 `s2o` CLI：可直接扫描本机 source、渲染并同步到 Vault，也可用于迁移、回填和管理操作。

## 核心能力

- **多来源会话采集**：Pi、DSH 等 source adapter，过滤无有效用户消息的会话，只保留 user / assistant 文本，正确处理 Markdown 代码块围栏。
- **敏感信息脱敏**：内置 GitHub Token、API Key、Bearer Token、密码等规则，支持自定义规则文件；日志与模型输入做脱敏处理。
- **Obsidian 友好输出**：稳定的 Frontmatter、日期/设备/项目/技术栈、`[[项目]]` 双链、消息锚点、受管文件块，支持人工 override 与冲突检测。
- **中心服务器流水线**：
  - `s2o-server ingest` 校验 bundle 协议 v1、路径安全、大小与数量限制；
  - 按内容 SHA256 归档，幂等去重，失败包进入 quarantine；
  - `process` 复用扫描/渲染/知识关联引擎，支持任务重试、状态查询与人工决定；
  - 单一写入者负责 Git 提交和推送，支持 fetch/rebase 重试、崩溃恢复，不 force-push。
- **标题与语义标签**：
  - 标题模型使用一组有代表性的 user 消息，输入输出受预算控制；
  - 技术/主题词表支持 `east-interactive/technology-taxonomy` 与 `github/explore` topics 同步；
  - 自由语义抽取 → 证据校验 → 跨块合并 → 最终筛选，输出主/辅标签、动作、证据引用，支持未知技术的 model-extension；
  - 模型输出采用简单文本行协议（`TAG|...` / `FINAL|...`），可自动重试，失败不阻塞主流程。
- **跨平台 Agent**：Linux/macOS/Windows 交叉编译；支持 Linux systemd user timer、macOS LaunchAgents、Windows Task Scheduler，调度安装默认 dry-run。
- **运维能力**：systemd 服务、nginx WebDAV 方法白名单、SQLite 在线备份、archive/vault 打包、SHA256 校验脚本。

## 仓库结构

| 路径 | 说明 |
| --- | --- |
| `cmd/s2o` | 单机/管理 CLI：init、scan、history、retitle、override、transfer、rebuild、schedule、sync |
| `cmd/s2o-server` | 中心服务器：ingest、process、run、taxonomy sync、tags rebuild、status |
| `cmd/s2o-agent` | 设备端轻量 Agent：扫描、打包、WebDAV 上传、调度安装 |
| `internal/source` | Pi / DSH 等 session source adapter |
| `internal/agent`、`internal/bundle` | Agent 扫描游标、bundle 打包/解包与 manifest 校验 |
| `internal/ingest` | 服务端 bundle 接收、SHA256 归档、quarantine、入队 |
| `internal/center` | 中心服务器配置映射与 ingest/process 编排 |
| `internal/app` | 扫描、授权、历史、标题、增强、回填、迁移、发布等核心业务 |
| `internal/store` | SQLite 状态、所有权、任务队列、标签与词表存储 |
| `internal/knowledge`、`internal/taxonomy`、`internal/tagging` | 词表、技术/主题库和语义标签生成 |
| `internal/render` | Obsidian Markdown、Frontmatter、官理块与项目页渲染 |
| `internal/redact` | 敏感信息脱敏规则 |
| `internal/gitsync` | Vault 的 Git 提交、推送、远端核对与恢复 |
| `internal/platform` | 跨平台调度器与进程锁 |
| `internal/llm` | 标题/标签/增强模型的 OpenAI 兼容客户端 |
| `deploy/` | systemd、nginx 配置模板与部署/运维手册 |
| `scripts/` | 完整发布构建、服务端/客户端部署、中心服务器回填与在线备份脚本 |
| `PLAN.md` | 分阶段开发计划与验收记录 |
| `design.md` | 架构、状态、渲染与 Git 发布设计 |
| `UC.md` | 用例与实现映射 |
| `HANDOFF.md` | 开发交接与生产部署现状 |

## 环境要求

- Go **1.25.5+**
- Git（Vault 同步需要）
- 可选：SQLite 无需单独安装，项目使用纯 Go 实现；`scripts/backup-center.sh`、`scripts/build-release.sh` 与 `scripts/deploy-center.sh` 需要 `python3`（部署脚本解析配置还需 PyYAML；nginx reload 需要 Docker）；`scripts/deploy-agent.sh` 需要 `bash`，构建时还需 Go，远程部署还需 `ssh`/`scp`

## 构建与验证

```bash
go build -trimpath -o bin/s2o        ./cmd/s2o
go build -trimpath -o bin/s2o-server ./cmd/s2o-server
go build -trimpath -o bin/s2o-agent  ./cmd/s2o-agent

go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
```

完整发布包（Agent + Server + 部署脚本）：

```bash
scripts/build-release.sh --version 0.2.0 --clean
# 输出到 dist/release/，生成排序并校验后的 SHA256SUMS
# 包含：
#   s2o-agent-<os>-<arch>[.exe] 及其 .tar.gz/.zip（linux/darwin/windows × amd64/arm64）
#   s2o-server-linux-{amd64,arm64} 及其 .tar.gz（含 systemd unit 与 VERSION）
#   s2o-deploy-scripts-0.2.0.tar.gz（服务端/客户端部署脚本与 deploy 模板）
# 也可只构建 Agent：scripts/build-agent-release.sh --version 0.2.0
```

部署脚本：

```bash
# 中心服务器（root）：构建/安装 s2o-server、systemd、nginx
sudo scripts/deploy-server.sh --dry-run
sudo scripts/deploy-server.sh
# deploy-server.sh 是 deploy-center.sh 的入口别名；支持 --skip-nginx / --bin / --version

# 设备端（本机或 SSH 远程）：构建/安装 s2o-agent、校验配置、安装调度
scripts/deploy-agent.sh --dry-run
scripts/deploy-agent.sh
scripts/deploy-agent.sh --host user@host --config /home/pi/.config/s2o-agent/config.yaml
# 不覆盖已有 config/token；远程部署需目标机已有配置和 token
```

## 快速开始

### 1. 单机模式

```bash
# 初始化配置与默认 Vault 元数据
bin/s2o init \
  --vault /absolute/path/to/obsidian-vault \
  --project my-project=/path/to/repo

# 预览扫描结果，不写入 Vault
bin/s2o scan --preview

# 执行扫描、脱敏、渲染与发布
bin/s2o scan

# 查看状态 / 手动同步
bin/s2o status
bin/s2o sync
```

更多管理操作见 `bin/s2o --help`。

### 2. 中心服务器模式

```bash
# 先按 deploy/README.md 准备 /etc/s2o-server/config.yaml、token 与 s2o 的 Git SSH key
# 本机部署/更新：构建、权限、systemd、nginx 一条命令完成（脚本不会生成或覆盖配置/密钥）
sudo scripts/deploy-server.sh --dry-run
sudo scripts/deploy-server.sh
# 不使用 webgate/nginx：sudo scripts/deploy-server.sh --skip-nginx

# 手动配置校验
bin/s2o-server config-check --config /etc/s2o-server/config.yaml

# 单次或常驻循环（systemd 推荐使用 run）
bin/s2o-server run --config /etc/s2o-server/config.yaml --once
bin/s2o-server run --config /etc/s2o-server/config.yaml --interval 30s

# 运维查询
bin/s2o-server status --config /etc/s2o-server/config.yaml --json
bin/s2o-server taxonomy sync --config /etc/s2o-server/config.yaml
bin/s2o-server tags rebuild --config /etc/s2o-server/config.yaml --all
```

生产部署、权限、nginx/frpc、备份与恢复见 [`deploy/README.md`](deploy/README.md)。

### 3. 设备端 Agent

发布包已包含 `config.example.yaml`、`README.txt` 与 `VERSION`：

```bash
# 示例：Linux/macOS 解压后安装到稳定路径（Windows 使用对应 .zip）
tar -xzf s2o-agent-darwin-arm64.tar.gz
cd s2o-agent-darwin-arm64
chmod +x s2o-agent
sudo install -m 0755 s2o-agent /usr/local/bin/s2o-agent
mkdir -p ~/.config/s2o-agent
cp config.example.yaml ~/.config/s2o-agent/config.yaml

# 先判断当前设备架构与版本
s2o-agent version

# 编辑 ~/.config/s2o-agent/config.yaml（Windows 默认 %APPDATA%\s2o-agent\config.yaml）
s2o-agent config-check --config ~/.config/s2o-agent/config.yaml
s2o-agent run --config ~/.config/s2o-agent/config.yaml --dry-run

# 调度安装默认 dry-run，确认后加 --apply
s2o-agent schedule install --config ~/.config/s2o-agent/config.yaml --interval 5
s2o-agent schedule install --config ~/.config/s2o-agent/config.yaml --interval 5 --apply
s2o-agent schedule status  --config ~/.config/s2o-agent/config.yaml --json
```

设备 Agent 配置示例：

```yaml
schema: 1
device_id: dev-1
timezone: Asia/Shanghai
webdav_url: https://s2o.example.com/dav/
username: dev-1
token_file: /home/user/.config/s2o-agent/token   # 或 token_env: S2O_AGENT_TOKEN
sources:
  - id: pi-main
    agent: pi
    root: /home/user/.pi/agent
  - id: dsh-main
    agent: dsh
    root: /home/user/.local/share/dsh
```

不要把真实 Token、API Key、私钥或生产配置提交到仓库。配置文件、token 文件应由本机部署时创建并设置最小权限（通常 `chmod 0600`）。

## 文档索引

- [`REQ.md`](REQ.md)：原始需求
- [`PLAN.md`](PLAN.md)：分阶段计划、已完成项与验收记录
- [`design.md`](design.md)：数据模型、状态机、渲染与 Git 发布设计
- [`UC.md`](UC.md)：用例与实现约定
- [`HANDOFF.md`](HANDOFF.md)：交接说明与当前生产部署状态
- [`deploy/README.md`](deploy/README.md)：中心服务器与 Agent 的部署、运维、备份和排障

## 安全与运行边界

- 仓库本身不包含真实 API Key、WebDAV Token、SSH 私钥或生产令牌；测试中的 `ghp_...`、`sk-...`、`TOPSECRET` 等均为固定假数据。
- 生产凭证应保存在仓库外（如 `/etc/s2o-server/`、systemd `EnvironmentFile`、用户私有 token 文件），并限制为最小权限。
- 中心服务器是唯一写入者和 Git 发布者；Agent 只上传原始 bundle，不直接写 Vault。
- 上传采用 `.part` → `MOVE` 原子发布；服务端校验失败进入 quarantine；Git 发布会检测受管文件冲突，不覆盖人工修改，不 force-push。
