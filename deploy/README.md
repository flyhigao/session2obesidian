# 部署与运维

本文件覆盖中心服务器的常驻部署、Nginx/frpc WebDAV 入口、设备端 Agent 部署与调度、备份恢复、权限/quarantine/配额和 Token 轮换。命令默认在仓库根目录执行；中心服务器路径以本机实际配置 `/etc/s2o-server/config.yaml`、`/var/lib/s2o` 为准。

## 1. 运行拓扑

| 组件 | 运行方式 | 入口/路径 |
| --- | --- | --- |
| `s2o-server` | systemd 常驻，用户 `s2o` | `/usr/local/bin/s2o-server`，每 30s 循环 ingest+process |
| `s2o-dufs` | systemd 常驻，用户 `s2o` | 仅监听 `127.0.0.1:8790`，配置 `/etc/s2o-dufs.yaml` |
| nginx | 本机容器 `webgate` | 监听 `0.0.0.0:80`，配置目录 `/srv/nginx/conf.d` → 容器 `/etc/nginx/conf.d` |
| frpc | systemd 常驻 | `s2o_webdav` 代理到 nginx:80；外部域名 `s2o.codet.net` |
| 数据目录 | `s2o:s2o` | `/var/lib/s2o`（state/archive/quarantine/vault/work/backups） |

WebDAV 请求链必须为：

```text
Agent -> https://s2o.codet.net/dav/ -> frps -> frpc -> nginx:80 -> dufs:8790
```

`dufs` 只绑定回环地址，`frpc` 指向 nginx 而不是 dufs。`s2o-agent` 通过 `PUT .part` 上传、`MOVE` 原子发布，因此 nginx 必须允许 `PUT/MOVE/HEAD/OPTIONS`（本仓库配置也允许只读 `GET`），拒绝 `DELETE/PATCH/POST`。`client_max_body_size` 默认 `40m`，必须不小于 Agent 的 `max_bundle_bytes`（默认 32 MiB）加清单开销。

## 2. 中心服务器部署

### 2.1 文件与权限

```bash
# 配置文件所在目录：s2o 只需要读权限（目录可遍历）
install -d -m 0750 -o root -g s2o /etc/s2o-server
chown root:s2o /etc/s2o-server/config.yaml /etc/s2o-server/vocab.yaml /etc/s2o-server/install_id
chmod 0640 /etc/s2o-server/config.yaml /etc/s2o-server/vocab.yaml /etc/s2o-server/install_id

# 可选：使用 api_key_env 时提供 systemd EnvironmentFile（mode 0600，root:root）
# install -m 0600 -o root -g root /path/to/server.env /etc/s2o-server/s2o-server.env

# 其余备份/旧配置只允许 root 读取
chown root:root /etc/s2o-server/*.bak 2>/dev/null || true
chmod 0600 /etc/s2o-server/*.bak 2>/dev/null || true

# 数据目录归 s2o；s2o-server 需要整个 /var/lib/s2o 可写，dufs 只用 dav
chown -R s2o:s2o /var/lib/s2o
chmod 0750 /var/lib/s2o
```

说明：

- 主机上的 `install_id`、`vocab.yaml` 和 active `config.yaml` 都必须是 `s2o` 可读；`install_id` 已存在时只会被读取，缺失时服务会尝试在配置目录创建，因此配置目录需允许 `s2o` 进入，但不建议给 `s2o` 写权限（文件不应被服务改写）。
- `config.yaml` 内含标题模型 API Key（或 `api_key_env`）与设备凭据引用，不能放进 Git 或日志。备份目录和配置备份必须继续由 root 保护。
- `/var/lib/s2o/dav` 已有 `s2o-dufs.service` 的 `ReadWritePaths`；`s2o-server.service` 的 `ReadWritePaths=/var/lib/s2o`。

### 2.2 安装与启动 systemd 服务

推荐使用仓库脚本 [`scripts/deploy-server.sh`](../scripts/deploy-server.sh)（即 [`scripts/deploy-center.sh`](../scripts/deploy-center.sh) 的入口别名）构建并部署/更新服务（已有生产主机也可安全重复执行）：

```bash
# 前置：配置、token、s2o 的 Git SSH key 已按 2.1/2.3 准备好；脚本不会生成或覆盖这些文件
sudo scripts/deploy-server.sh --dry-run     # 只打印将执行的操作，并校验当前配置
sudo scripts/deploy-server.sh               # 构建、安装并重启 s2o-server，安装/重载 nginx
sudo scripts/deploy-server.sh --skip-nginx  # 不管理 nginx 的主机
```

脚本行为：

- 需要 root、`python3`（PyYAML）、`install`、`systemctl`、`runuser`；从零构建还需要 Go；nginx 步骤需要 Docker 且容器 `webgate` 正在运行（可用 `--nginx-container` 改名或 `--skip-nginx` 跳过）。
- 读取 `-c/--config`（默认 `/etc/s2o-server/config.yaml`）中的 `serve_root`、`archive_dir`、`quarantine_dir`、`work_dir`、`state_db`、`vault_repo`，创建缺失目录并把数据目录权限设为 `s2o:s2o 0750`；配置目录为 `root:s2o 0750`，配置文件为 `root:s2o 0640`；缺失 `install_id` 时自动生成 32 位十六进制标识（不覆盖已有文件）。
- 如缺少 `s2o` 系统用户/组会自动创建；支持 `--bin PATH` 安装已有二进制（默认执行 `go build -trimpath -ldflags="-s -w -X main.version=..."`，可用 `--version` 指定版本），安装前以 `s2o` 用户运行 `config-check` 校验配置。
- 安装 `/usr/local/bin/s2o-server` 与 `/etc/systemd/system/s2o-server.service`（自定义 `--config` 时替换 unit 中的配置路径），执行 `daemon-reload`、`enable`、`restart` 并确认服务为 active；`--no-restart` 可跳过重启。
- 安装 [`deploy/nginx/s2o-webdav.conf`](nginx/s2o-webdav.conf) 到 `/srv/nginx/conf.d/s2o-webdav.conf`（可用 `--nginx-dest` 修改），执行 `nginx -t` 与 reload；失败时恢复旧配置。
- 检查 `/etc/frp/frpc.toml`（可用 `S2O_FRPC_CONFIG` 指定）中 `s2o_webdav` 是否指向 `localPort = 80`，不匹配仅警告。

手动部署步骤（脚本的等价操作）：

```bash
go build -trimpath -o /usr/local/bin/s2o-server ./cmd/s2o-server
install -m 0644 deploy/systemd/s2o-server.service /etc/systemd/system/s2o-server.service
systemctl daemon-reload
systemctl enable --now s2o-server.service
systemctl status s2o-server.service
journalctl -u s2o-server.service -f
```

服务文件位于 [`deploy/systemd/s2o-server.service`](systemd/s2o-server.service)，以 `s2o` 用户运行：

```text
ExecStart=/usr/local/bin/s2o-server run --config /etc/s2o-server/config.yaml --interval 30s
```

`run` 是单一常驻循环（ingest+process），不需要额外 timer；默认每 30 秒轮询新 bundle，并且按配置 `process.failed_tag_retry_minutes`（默认 30 分钟）重新扫描并重试之前累计的标签失败会话；命令行 `--error-retry-interval` 可临时覆盖该配置。服务退出码非零会自动重启，`SIGTERM` 停循环。部署前先验证配置：

```bash
runuser -u s2o -- /usr/local/bin/s2o-server config-check --config /etc/s2o-server/config.yaml
runuser -u s2o -- /usr/local/bin/s2o-server status --config /etc/s2o-server/config.yaml --json
```

如果需要人工运行 `rebuild-center.sh`，先停止服务，避免与运行中的 `run` 进程抢锁：

```bash
systemctl stop s2o-server.service
# 运行重建/回填工具
systemctl start s2o-server.service
```

### 2.3 Git/SSH 权限

`vault_repo` 的 origin 是 GitHub SSH 地址（本机为 `flyhigao/obsidian_1`）。服务以 `s2o` 运行，SSH 必须使用 `/var/lib/s2o/.ssh`，不能依赖 root 的 `~/.ssh`：

```bash
install -d -m 0700 -o s2o -g s2o /var/lib/s2o/.ssh
# 将具有该仓库写权限的 deploy key 放到 /var/lib/s2o/.ssh/id_ed25519（或 id_rsa）
install -m 0600 -o s2o -g s2o /path/to/deploy_key /var/lib/s2o/.ssh/id_ed25519
ssh-keyscan -t ed25519 github.com > /var/lib/s2o/.ssh/known_hosts  # 首次使用前核对指纹
chmod 0600 /var/lib/s2o/.ssh/known_hosts
chown s2o:s2o /var/lib/s2o/.ssh/known_hosts
runuser -u s2o -- env HOME=/var/lib/s2o git -C /var/lib/s2o/vault ls-remote origin
```

生产建议使用独立 GitHub Deploy Key（只授权目标仓库），不要复用个人 SSH key。当前主机如暂时复用已有 key，也应纳入后续轮换清单；`ProtectHome=true` 使服务看不到 `/root/.ssh`。

### 2.4 nginx 配置

仓库配置文件：[`deploy/nginx/s2o-webdav.conf`](nginx/s2o-webdav.conf)。本机的 nginx 在 `webgate` 容器内，host 目录 `/srv/nginx/conf.d` 挂载到容器 `/etc/nginx/conf.d`：

```bash
install -m 0644 deploy/nginx/s2o-webdav.conf /srv/nginx/conf.d/s2o-webdav.conf
docker exec webgate nginx -t
docker exec webgate nginx -s reload
```

`00-default.conf` 是该容器的 default server；新文件必须包含 `server_name s2o.codet.net`。确认 `webgate` 挂载是 host 可写、容器内只读，之后 reload：

```bash
docker inspect webgate --format '{{range .Mounts}}{{.Source}} -> {{.Destination}} (rw={{.RW}}){{"\n"}}{{end}}'
```

验收（本机无认证时应得到 dufs 的 `401`，而不是 default server 的 `404`）：

```bash
curl -sS -D - -o /dev/null -H 'Host: s2o.codet.net' http://127.0.0.1/dav/dev-1/
# 期望 HTTP/1.1 401 Unauthorized（dufs 认证页/头部）
curl -sS -o /dev/null -w '%{http_code}\n' -X DELETE -H 'Host: s2o.codet.net' http://127.0.0.1/dav/dev-1/inbox/test
# 期望 405 Method Not Allowed
ss -lntp | grep -E '(:80 |:8790 )'
# nginx 0.0.0.0:80；dufs 127.0.0.1:8790；不得有 0.0.0.0:8790
```

### 2.5 frpc 与 frps 检查

当前主机 `/etc/frp/frpc.toml` 的 `s2o_webdav` 代理曾指向 `localPort=8790`，部署 nginx 后必须改成：

```toml
[[proxies]]
name = "s2o_webdav"
type = "http"
localIP = "127.0.0.1"
localPort = 80
customDomains = ["s2o.codet.net"]
```

```bash
# 修改并确认后重启
systemctl restart frpc.service
systemctl status frpc.service
```

需要核对的边界：

1. frpc 的 `s2o_webdav.localPort` 必须是 `80`（nginx），不能是 `8790`。
2. frps 侧域名 vhost 的流量必须经过 nginx；如果 frps 还直接暴露 dufs 端口或另有 DNS 记录指向 dufs，应删除。
3. 公网只暴露 frps/nginx 所需的 HTTPS/域名入口；主机防火墙和云安全组不要开放 `8790`。Dufs 已只绑定 `127.0.0.1`，这是最后一道本地防线。
4. 自定义域名证书和 DNS 由 frps/nginx 侧统一处理；`s2o-webdav.conf` 的 `listen 80` 是容器内 HTTP，外部 TLS 终止按现有 frps/网关方式配置。

## 3. 设备端 Agent 部署

### 3.1 构建

推荐使用发布脚本在仓库根目录一次生成完整发布包（Agent + Server + 部署脚本 + `SHA256SUMS`）：

```bash
scripts/build-release.sh --version 0.2.0 --clean
# 输出目录：dist/release/（被 .gitignore 忽略；--out-dir 可改）
# 只构建部分平台：--agent-targets linux/amd64,darwin/arm64,windows/amd64
# 仅 Agent：scripts/build-agent-release.sh --version 0.2.0
```

- 版本号通过 `-X main.version=...` 注入二进制，并写入包内 `VERSION`；未传 `--version` 时依次取 `$S2O_AGENT_VERSION`、`git describe --tags --always --dirty`，否则为 `dev`。
- 每个压缩包顶层目录为 `s2o-agent-<os>-<arch>/`，包含二进制、`config.example.yaml`（来自 [`deploy/agent/config.example.yaml`](agent/config.example.yaml)）、`README.txt`（来自 [`deploy/agent/README.txt`](agent/README.txt)）和 `VERSION` 模板/文件。
- `windows` 压缩包内为 `s2o-agent.exe`，`darwin/linux` 压缩包内为 `s2o-agent`；同时把原始二进制复制到输出目录并生成排序后的 `SHA256SUMS`，脚本会自动校验。

关键产物：

- `s2o-agent-windows-amd64.exe` / `s2o-agent-windows-amd64.zip`：Win64（x86_64）
- `s2o-agent-darwin-arm64` / `.tar.gz`：Apple Silicon Mac mini（M 系列）
- `s2o-agent-darwin-amd64` / `.tar.gz`：Intel Mac mini / Intel Mac
- 同时生成 Linux amd64/arm64、Windows arm64 及 `SHA256SUMS`。

等价的单独交叉编译命令（按设备平台选择）：

```bash
mkdir -p dist
GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/s2o-agent-linux-amd64   ./cmd/s2o-agent
GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o dist/s2o-agent-linux-arm64   ./cmd/s2o-agent
GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/s2o-agent-darwin-amd64  ./cmd/s2o-agent
GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o dist/s2o-agent-darwin-arm64  ./cmd/s2o-agent
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/s2o-agent-windows-amd64.exe ./cmd/s2o-agent
GOOS=windows GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o dist/s2o-agent-windows-arm64.exe ./cmd/s2o-agent
```

macOS 首次运行需 `chmod +x s2o-agent`；若从浏览器下载被 Gatekeeper 隔离，可执行 `xattr -dr com.apple.quarantine s2o-agent`。

将对应二进制安装到稳定路径（调度器会记录可执行文件路径；移动后需重新安装调度）。**先安装稳定路径，再执行 `schedule install`**。

### 3.1.1 一键部署脚本

仓库根目录提供 [`scripts/deploy-agent.sh`](../scripts/deploy-agent.sh)，用于本机或 SSH 远程部署/更新 Agent（不会生成或覆盖配置与 token）：

```bash
# 本机：构建、安装到 ~/.local/bin/s2o-agent、config-check、dry-run、安装 5 分钟调度
scripts/deploy-agent.sh --dry-run
scripts/deploy-agent.sh

# 远程（目标机需已有 config.yaml 和 token 文件；支持 Linux/macOS POSIX SSH 目标）
scripts/deploy-agent.sh --host user@host \
  --config /home/pi/.config/s2o-agent/config.yaml

# 已有二进制 / 不安装调度 / 自定义调度间隔
scripts/deploy-agent.sh --bin dist/s2o-agent-linux-amd64 --no-schedule
scripts/deploy-agent.sh --interval 10
```

脚本会备份旧二进制为 `s2o-agent.bak.<timestamp>`，执行 `config-check` 与 `run --dry-run`，默认安装/更新每 5 分钟检查一次的用户级调度。Windows 请使用发布包 `.zip` 并参考 3.3 的 PowerShell 手动安装步骤。

### 3.2 设备配置与 token

 Agent 配置默认位置为 `$S2O_AGENT_CONFIG` 或 `$XDG_CONFIG_HOME/s2o-agent/config.yaml`（Linux 常为 `~/.config/s2o-agent/config.yaml`，Windows 为 `%APPDATA%\s2o-agent\config.yaml`；macOS 按 `os.UserConfigDir()` 规则）。发布包内的 `config.example.yaml` 与 [`deploy/agent/config.example.yaml`](agent/config.example.yaml) 相同，可复制后修改。最小示例：

```yaml
schema: 1
device_id: dev-1
# device_name 可省略；省略时按主机名/非 DHCP IP 规则生成
timezone: Asia/Shanghai
webdav_url: https://s2o.codet.net/dav/
username: dev-1
token_file: /home/pi/.config/s2o-agent/token   # 或 token_env: S2O_AGENT_TOKEN
max_bundle_bytes: 33554432                     # 默认 32 MiB；不得超过服务端/nginx 限制
upload_interval_hours: 3                       # 上传 slot 间隔，默认 3；必须整除 24（1/2/3/4/6/8/12/24）
sources:
  - id: pi-main
    agent: pi
    root: /home/pi/.pi/agent
  - id: dsh-main
    agent: dsh
    root: /home/pi/.local/share/dsh
```

- `token_file` 必须存在、是普通文件、不是 symlink、权限 0600、单行；`token_env` 与 `token_file` 二选一。不要将 token 写入命令行或仓库。
- `sources[].root` 必须存在且不是 symlink；当前阶段每个 source 对应一个 agent 目录。source 的 `id`/`agent` 用 `[a-z0-9]`、`-`、`_` 等标识符（以 `config-check` 为准）。
- `webdav_url` 必须是 `https://`（本机回环测试除外），路径会规范为以 `/` 结尾；不要带 query/fragment/credentials。
- `upload_interval_hours` 控制上传 slot 间隔（默认 3 小时，即本地 `00:00`、`03:00`、…、`21:00`）；必须整除 24，可选 `1/2/3/4/6/8/12/24`。
- `state_file`/`cache_dir` 默认在 agent 配置目录（通常 `~/.config/s2o-agent/state.json` 与 `~/.config/s2o-agent/bundles`），不能指向 source root 内部。

验证配置和首次运行：

```bash
s2o-agent config-check --config ~/.config/s2o-agent/config.yaml
s2o-agent run --config ~/.config/s2o-agent/config.yaml --dry-run   # 只检查，不写状态，不上传
s2o-agent run --config ~/.config/s2o-agent/config.yaml --force     # 忽略当前 slot 已检查状态，立即执行
s2o-agent schedule status --config ~/.config/s2o-agent/config.yaml
```

Agent 按本地时区每 3 小时一个 slot（`00:00`、`03:00`、`06:00`、`09:00`、`12:00`、`15:00`、`18:00`、`21:00`）上传；`run` 可以高频唤起，但同一 slot 已经完整检查后会跳过，除非 `--force`/`--full`。`--dry-run` 不写状态、不上传。上传使用 `PUT <.tar.gz>.part` 后 `MOVE` 到目标名；服务端只消费完整 `.tar.gz`。

### 3.3 设备端定时任务

所有平台都先 dry-run，再 `--apply`；`--interval` 单位为分钟（1..1440，默认 5）。调度命令会使用当前可执行文件路径和 `--config` 传入的配置路径，因此请先将二进制安装到固定位置。

**Linux（systemd user timer）**

```bash
s2o-agent schedule install --config ~/.config/s2o-agent/config.yaml --interval 5          # 只打印将写入的文件/命令
s2o-agent schedule install --config ~/.config/s2o-agent/config.yaml --interval 5 --apply
# 无交互登录时需要 linger，否则 user manager 不常驻
loginctl enable-linger "$USER"
s2o-agent schedule status --config ~/.config/s2o-agent/config.yaml
# 卸载
s2o-agent schedule uninstall --config ~/.config/s2o-agent/config.yaml --apply
```

Linux 写入 `~/.config/systemd/user/s2o.service` 与 `s2o.timer`，timer 在启动约 20 秒后首次触发，之后每 N 分钟触发。systemd 用户服务环境中 `PATH` 可能不包含二进制所在目录，建议使用绝对二进制路径并安装调度后检查 `systemctl --user list-timers s2o.timer`。

**macOS（LaunchAgents）**

```bash
s2o-agent schedule install --config "$HOME/.config/s2o-agent/config.yaml" --interval 5
s2o-agent schedule install --config "$HOME/.config/s2o-agent/config.yaml" --interval 5 --apply
s2o-agent schedule status --config "$HOME/.config/s2o-agent/config.yaml"
# 卸载
s2o-agent schedule uninstall --config "$HOME/.config/s2o-agent/config.yaml" --apply
```

macOS 使用 `~/Library/LaunchAgents/com.flyhigao.session2obesidian.plist` 并调用 `launchctl`；如系统提示未授权，检查“登录项/允许后台运行”。

**Windows（Task Scheduler）**

```powershell
s2o-agent.exe schedule install --config "$env:APPDATA\s2o-agent\config.yaml" --interval 5
s2o-agent.exe schedule install --config "$env:APPDATA\s2o-agent\config.yaml" --interval 5 --apply
s2o-agent.exe schedule status --config "$env:APPDATA\s2o-agent\config.yaml"
# 卸载
s2o-agent.exe schedule uninstall --config "$env:APPDATA\s2o-agent\config.yaml" --apply
```

Windows 创建计划任务 `\S2O\Session2Obsidian`；使用当前用户上下文（如未登录运行时需在任务计划程序中确认运行账户/存储密码）。所有平台均可加 `--json` 做自动化集成。

## 4. 中心服务器运维

### 4.1 备份

仓库脚本 [`scripts/backup-center.sh`](../scripts/backup-center.sh) 做在线 SQLite 备份并按目录打包：

```bash
sudo scripts/backup-center.sh --dry-run
sudo scripts/backup-center.sh --keep 5
```

默认输出到 `<state_db 所在目录>/backups/backup-YYYYmmdd-HHMMSS`（本机 `/var/lib/s2o/backups`），包含：

- `state.db`：通过 Python `sqlite3.backup()` 的在线一致性备份，保留 WAL 中已提交内容；
- `archive.tar.gz`：`archive_dir` 原始 bundle/归档；
- `vault.tar.gz`：`vault_repo` 完整目录（含 `.git`）；
- `config.yaml`（0600）：服务配置副本，含敏感 Token/API Key；
- `vault-head.txt`、`vault-status.txt`、`MANIFEST.txt`、`SHA256SUMS`。

脚本设置 `umask 077`，备份根目录/备份目录 `700`，默认保留最新 5 个 `backup-*`；`-c/--config` 可指定其他配置，`-k/--keep N` 调整保留数，`--dry-run` 不写文件。建议用 root 运行并定期调度（例如 cron）：

```cron
# 每天 03:20 备份，日志写入 syslog 或私有文件
20 3 * * * /opt/session2obesidian/scripts/backup-center.sh --keep 7 >>/var/log/s2o-backup.log 2>&1
```

注意：不要把备份目录放进 WebDAV 的 `serve_root` 或 Git 仓库；`config.yaml` 含密钥，备份介质需加密/限制访问。

**恢复演练（先停服务）**：

```bash
systemctl stop s2o-server.service
# 选择备份目录并校验 SHA256SUMS
(cd /var/lib/s2o/backups/backup-YYYYmmdd-HHMMSS && sha256sum -c SHA256SUMS)
# 恢复 state/archive/vault（示例路径按备份内目录名调整；先保留当前目录副本）
install -d -m 0750 -o s2o -g s2o /var/lib/s2o
# 解包 archive.tar.gz / vault.tar.gz 到 /var/lib/s2o
# 将 state.db 放回 config.state_db 指定路径；必要时删除 state.db-wal/state.db-shm
chown -R s2o:s2o /var/lib/s2o
systemctl start s2o-server.service
runuser -u s2o -- /usr/local/bin/s2o-server config-check --config /etc/s2o-server/config.yaml
```

恢复后检查 vault `git status`/`HEAD`、未处理 batch 和日志。`scripts/rebuild-center.sh` 是**破坏性从 raw/archive 重建 vault 的运维工具**，不是备份；运行前先停服务并确认备份可用。若 vault 有未提交的人工修改，先备份/提交其内容；重建不会保留未备份的人工修改。

### 4.2 日志与状态

```bash
journalctl -u s2o-server.service -n 200 --no-pager
journalctl -u s2o-server.service -f
journalctl -u s2o-dufs.service -n 100 --no-pager
journalctl -u frpc.service -n 100 --no-pager
s2o-server config-check --config /etc/s2o-server/config.yaml
s2o-server status --config /etc/s2o-server/config.yaml --json
```

- 服务日志不得输出 Token/API Key；配置检查/HTTP 错误体也应避免包含凭据。排查时不要在命令行拼接 `Authorization` 或 paste 完整配置到工单。
- journald 接管历史日志；如需长期保留，配置 `/etc/systemd/journald.conf` 的 `SystemMaxUse`/`MaxRetentionSec` 或外部日志收集。
- `s2o-server status --json` 可用于 cron/监控检查失败 batch、vault 冲突和 quarantine 计数。

### 4.3 Quarantine（隔离区）

设备上传的 `.tar.gz` 在 `serve_root/<device>/inbox` 被校验；以下情况会移到 `quarantine/<device>/<sha前16位>-<原文件名>`（重名加 `-<i>-`）并记录错误，不进入加工：

- manifest/schema/路径非法、symlink/非普通文件、文件超限或解压后总大小超限；
- 归档损坏、SHA256 不匹配、非法相对路径穿越或 `..`；
- 其他完整性校验失败。

处理流程：

1. 在 `quarantine/<device>/` 查看文件名与 `s2o-server status --json` 的错误；不要直接删除未知来源文件。
2. 修改设备端配置/源文件并重新生成 bundle 后，用新文件名上传；如果只是传输损坏，重新上传完整包（`.tar.gz`）。
3. 确认问题已修复并留存原因后，再清理隔离文件；隔离文件默认不自动重试，也不会被 `ingest` 自动移回 inbox。
4. 不要手工修改 `state.db`；需要重放时通过正常 inbox 重新投递或使用专门的回填流程。

### 4.4 配额与保留

- 单包限制由中心 `ingest_config.limits` 和 Agent `max_bundle_bytes` 共同约束；默认 `max_bundle_bytes=32 MiB`，Agent 硬上限 32 MiB；nginx `client_max_body_size=40m` 必须覆盖实际包体。不要单方面放大 Agent 限制而忘记 nginx/服务端限制。
- 服务端还限制解压后总量、单文件大小、文件数和路径长度（见 `internal/bundle`/`internal/ingest/config.go` 默认值）；超限直接 quarantine。
- 当前没有内置自动清理 archive/vault/quarantine/backups 的保留策略，运维需按磁盘容量设置监控和人工/定时清理：
  - 不要删除仍可能用于重建 vault 的 `archive_dir`；
  - `quarantine` 和 `backups` 按排查/保留周期清理；
  - `vault` 的 Git 历史会增长，定期检查仓库体积，必要时做受控归档；
  - 用 `df`、du、监控告警监控 `/var/lib/s2o`，在磁盘满之前处理。
- 可用文件系统配额或独立分区限制 `/var/lib/s2o`；备份介质同样需要容量/保留策略。

### 4.5 Token 与凭据轮换

**WebDAV 设备 Token**

1. 生成新随机 token：`NEW_TOKEN=$(openssl rand -hex 32)`（不要记录到 shell history；可在受控终端执行）。
2. 更新 `/etc/s2o-dufs.yaml` 中对应设备的 auth 行（格式 `- '<device-id>:<token>@/<device-id>:rw'`），保持文件权限（至少 0600，`s2o` 可读；由 root/服务账户管理）。
3. `systemctl restart s2o-dufs.service`；确认 dufs 仍只监听 `127.0.0.1:8790`。
4. 在设备端更新 token 文件（`chmod 600`）或 `token_env` 来源，不写入命令行/仓库。
5. 用 `s2o-agent run --dry-run` 后 `--force` 验证上传；再用旧 token 请求应得到 401（不要用生产大文件测试）。
6. 轮换期间旧 token 立即失效；所有设备更新完成前需安排窗口。

**标题模型 API Key**

1. 在模型服务侧生成/切换 key；更新 `/etc/s2o-server/config.yaml` 中 `title_model.api_key`（直接写）或 `title_model.api_key_env` 指向的环境变量及 `/etc/s2o-server/s2o-server.env`（0600）。本机当前使用 `api_key` 形式。
2. `systemctl restart s2o-server.service`（或等下一次任务）；确认 `config-check` 与服务日志无鉴权错误。
3. 旧 key 在服务端撤销；不要把 key 放入 Git、备份到公共位置或粘贴到聊天/工单。备份中的 `config.yaml` 也是敏感文件，按同样规则保护。

**标题/标签模型回退**

- `title_model.fallback_base_urls` 可配置多个 OpenAI 兼容端点；服务按 `base_url` → 各 fallback 顺序尝试，全部失败时停止本次模型任务并记录错误，不做本地内容回退。
- 本机当前主端点 `https://zxai.codet.net/v1-openai`，备用 `http://172.20.16.90:8080/v1-openai`，模型 `zxai`。`taxonomy` 未单独配置 `base_url` 时继承 `title_model` 的端点链。
- 标题生成仍使用 `title_model.chat_template_kwargs.enable_thinking: false` 且 `max_tokens=128`，避免推理耗尽短标题预算。
- 标签生成可在 `taxonomy` 中单独覆盖 `chat_template_kwargs`、`reasoning_effort`、`chunk_max_tokens`、`final_max_tokens` 和 `timeout_seconds`。本机当前启用标签 thinking：`enable_thinking: true`、`reasoning_effort: low`、`chunk_max_tokens: 8192`、`final_max_tokens: 8192`、`timeout_seconds: 600`。
- 实测 `reasoning_effort` 支持 `low`/`high`/`xhigh`（`medium` 会被端点拒绝）；8192 预算下 `low` 可完成 4/4 chunk，`high`/`xhigh` 仍可能截断或返回空正文，若使用它们需把 `chunk_max_tokens` 提高到 16384 并接受更长时间。调用仍按 `base_url` → fallback 顺序尝试，全部失败时记录错误并停止本次模型任务。

**Git SSH Deploy Key**

1. 生成独立 ed25519 deploy key（不设置/安全保管口令；仅授权目标仓库写权限）：
   `ssh-keygen -t ed25519 -f /var/lib/s2o/.ssh/id_ed25519 -N ''`
2. 把公钥添加到目标仓库的 Deploy Keys（写权限），只允许该仓库。
3. 以 `s2o` 测试 `git -C /var/lib/s2o/vault ls-remote origin`；更新 `known_hosts` 时核对 GitHub 官方指纹。
4. 撤销旧 key 后观察下一次 push；不要复用 root 的个人 key，避免服务权限扩大到其他仓库。

### 4.6 快速验收清单

```bash
# 1) 二进制与配置
go build ./...
runuser -u s2o -- /usr/local/bin/s2o-server config-check --config /etc/s2o-server/config.yaml
# 2) 服务与进程
systemctl is-enabled s2o-server.service
systemctl is-active s2o-server.service
# 3) WebDAV 入口（401 证明到达 dufs；405 证明方法限制生效）
curl -sS -o /dev/null -w 'dav=%{http_code}\n' -H 'Host: s2o.codet.net' http://127.0.0.1/dav/dev-1/
# 4) 端口边界
ss -lntp | grep -E '(:80 |:8790 )'
# 5) 备份
scripts/backup-center.sh --dry-run
# 6) 发布链路
runuser -u s2o -- git -C /var/lib/s2o/vault ls-remote origin
```
