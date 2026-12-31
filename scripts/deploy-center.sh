#!/usr/bin/env bash
# Deploy or update the Session2Obsidian center server on this Linux host.
# Builds/installs s2o-server, s2o-server.service, permissions and (optionally)
# the nginx WebDAV entry. Config files, tokens and Git keys are never generated;
# a missing install_id is generated as a non-secret 32-hex install identifier.
set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"

CONFIG="${S2O_SERVER_CONFIG:-/etc/s2o-server/config.yaml}"
DATA_ROOT="/var/lib/s2o"
BIN_SRC="${S2O_SERVER_BIN:-}"
BIN_DEST="/usr/local/bin/s2o-server"
UNIT_SRC="$REPO_ROOT/deploy/systemd/s2o-server.service"
UNIT_DEST="/etc/systemd/system/s2o-server.service"
NGINX_SRC="$REPO_ROOT/deploy/nginx/s2o-webdav.conf"
NGINX_DEST="/srv/nginx/conf.d/s2o-webdav.conf"
NGINX_CONTAINER="${S2O_NGINX_CONTAINER:-webgate}"
FRPC_CONFIG="${S2O_FRPC_CONFIG:-/etc/frp/frpc.toml}"
SKIP_NGINX=0
NO_RESTART=0
DRY_RUN=0
VERSION=""
TMP_DIR=""

usage() {
  cat <<'EOF'
Usage: scripts/deploy-center.sh [options]

Build and deploy s2o-server on this Linux host:
  1. build ./cmd/s2o-server (or install --bin PATH)
  2. ensure s2o user, config permissions and data directories
  3. validate config as user s2o
  4. install /usr/local/bin/s2o-server and s2o-server.service
  5. install nginx s2o-webdav.conf and reload container webgate (unless skipped)
  6. enable/restart s2o-server.service and verify it is active
Config files, WebDAV tokens, model keys and Git SSH keys are never created or
overwritten by this script; pre-create /etc/s2o-server/config.yaml and the
s2o user's ~/.ssh keys before deploying.

Options:
  -c, --config PATH       Server config path (default: $S2O_SERVER_CONFIG or
                          /etc/s2o-server/config.yaml)
      --bin PATH          Install an existing s2o-server binary instead of building
      --version VERSION   Version injected when building (default: git describe)
      --skip-nginx        Do not install or reload deploy/nginx/s2o-webdav.conf
      --nginx-container N Docker container running nginx (default: webgate)
      --nginx-dest PATH   Host path for nginx config (default: /srv/nginx/conf.d/s2o-webdav.conf)
      --no-restart        Install/enable service but do not restart it
      --dry-run           Print actions without modifying the host
  -h, --help              Show this help

Environment: S2O_SERVER_CONFIG, S2O_SERVER_BIN, S2O_NGINX_CONTAINER,
S2O_FRPC_CONFIG
EOF
}

die() {
  printf 'deploy-center: error: %s\n' "$*" >&2
  exit 1
}

run() {
  if (( DRY_RUN )); then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

cleanup() {
  if [[ -n "$TMP_DIR" && -d "$TMP_DIR" ]]; then
    rm -rf -- "$TMP_DIR"
  fi
}
trap cleanup EXIT

while [[ $# -gt 0 ]]; do
  case "$1" in
    -c|--config)
      [[ $# -ge 2 ]] || die "$1 requires a path"
      CONFIG="$2"
      shift 2
      ;;
    --bin)
      [[ $# -ge 2 ]] || die "--bin requires a path"
      BIN_SRC="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 ]] || die "--version requires a value"
      VERSION="$2"
      shift 2
      ;;
    --skip-nginx)
      SKIP_NGINX=1
      shift
      ;;
    --nginx-container)
      [[ $# -ge 2 ]] || die "--nginx-container requires a name"
      NGINX_CONTAINER="$2"
      shift 2
      ;;
    --nginx-dest)
      [[ $# -ge 2 ]] || die "--nginx-dest requires a path"
      NGINX_DEST="$2"
      shift 2
      ;;
    --no-restart)
      NO_RESTART=1
      shift
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "unknown argument: $1 (try --help)"
      ;;
  esac
done

[[ -f "$CONFIG" ]] || die "server config not found: $CONFIG"
[[ -r "$CONFIG" ]] || die "server config is not readable: $CONFIG"
CONFIG_DIR="$(cd -- "$(dirname -- "$CONFIG")" && pwd)"
CONFIG="$CONFIG_DIR/$(basename -- "$CONFIG")"
[[ -f "$UNIT_SRC" ]] || die "missing systemd unit template: $UNIT_SRC"
if (( SKIP_NGINX == 0 )); then
  [[ -f "$NGINX_SRC" ]] || die "missing nginx config template: $NGINX_SRC"
fi
if (( DRY_RUN == 0 )); then
  [[ ${EUID:-$(id -u)} -eq 0 ]] || die "must run as root (or use --dry-run)"
fi
command -v python3 >/dev/null 2>&1 || die "python3 is required"
command -v install >/dev/null 2>&1 || die "install is required"
command -v systemctl >/dev/null 2>&1 || die "systemctl is required"

if [[ -n "$BIN_SRC" ]]; then
  [[ -f "$BIN_SRC" ]] || die "binary not found: $BIN_SRC"
  [[ -x "$BIN_SRC" ]] || die "binary is not executable: $BIN_SRC"
fi

# Resolve config paths the same way as the server: missing optional fields use
# siblings of serve_root. NUL separators keep arbitrary path characters safe.
PARSE_TMP="$(mktemp)"
cleanup_parse() { rm -f -- "$PARSE_TMP"; }
trap 'cleanup_parse; cleanup' EXIT

if ! python3 - "$CONFIG" >"$PARSE_TMP" <<'PY'
import os
import sys

try:
    import yaml
except Exception as exc:
    sys.exit(f"PyYAML is required to read config: {exc}")

config_path = sys.argv[1]
try:
    with open(config_path, "r", encoding="utf-8") as fh:
        cfg = yaml.safe_load(fh) or {}
except Exception as exc:
    sys.exit(f"cannot read config {config_path}: {exc}")
if not isinstance(cfg, dict):
    sys.exit("config root must be a mapping")

base_dir = os.path.dirname(os.path.abspath(config_path))

def resolve(value):
    value = os.path.expanduser(value)
    if not os.path.isabs(value):
        value = os.path.join(base_dir, value)
    return os.path.normpath(value)

def path_value(key, default=None):
    raw = cfg.get(key)
    if raw is None or (isinstance(raw, str) and not raw.strip()):
        if not default:
            return ""
        return resolve(default)
    if not isinstance(raw, str):
        sys.exit(f"config {key} must be a path string")
    return resolve(raw.strip())

serve_root = cfg.get("serve_root")
if not isinstance(serve_root, str) or not serve_root.strip():
    sys.exit("config serve_root is required")
serve_root = resolve(serve_root.strip())
serve_base = os.path.dirname(serve_root)

# Defaults for archive/quarantine/work/state_db are relative to serve_root's
# parent, not the config directory, matching internal/ingest/config.go.
values = [
    serve_root,
    path_value("archive_dir", os.path.join(serve_base, "archive")),
    path_value("quarantine_dir", os.path.join(serve_base, "quarantine")),
    path_value("work_dir", os.path.join(serve_base, "work")),
    path_value("state_db", os.path.join(serve_base, "state.db")),
    path_value("vault_repo", ""),
]
for value in values:
    if value and not os.path.isabs(value):
        sys.exit(f"resolved config path is not absolute: {value}")
sys.stdout.write("\0".join(values) + "\0")
PY
then
  rm -f -- "$PARSE_TMP"
  die "failed to parse config: $CONFIG"
fi
mapfile -d '' -t CFG_VALUES < "$PARSE_TMP"
rm -f -- "$PARSE_TMP"
trap 'cleanup' EXIT
[[ ${#CFG_VALUES[@]} -eq 6 ]] || die "failed to parse paths from $CONFIG"

SERVE_ROOT="${CFG_VALUES[0]}"
ARCHIVE_DIR="${CFG_VALUES[1]}"
QUARANTINE_DIR="${CFG_VALUES[2]}"
WORK_DIR="${CFG_VALUES[3]}"
STATE_DB="${CFG_VALUES[4]}"
VAULT_REPO="${CFG_VALUES[5]}"

echo "deploy-center: config=$CONFIG"
echo "deploy-center: binary=$BIN_DEST service=s2o-server.service"
if (( SKIP_NGINX == 0 )); then
  echo "deploy-center: nginx=$NGINX_DEST container=$NGINX_CONTAINER"
else
  echo "deploy-center: nginx=skipped"
fi

# 1. Ensure the service account exists.
if ! getent group s2o >/dev/null 2>&1; then
  if (( DRY_RUN )); then
    echo "[dry-run] groupadd --system s2o"
  else
    groupadd --system s2o
  fi
fi
if ! id s2o >/dev/null 2>&1; then
  NOLOGIN="$(command -v nologin || true)"
  [[ -n "$NOLOGIN" ]] || NOLOGIN="/usr/sbin/nologin"
  if (( DRY_RUN )); then
    printf '[dry-run] useradd --system --gid s2o --home-dir %q --shell %q --no-create-home s2o\n' "$DATA_ROOT" "$NOLOGIN"
  else
    useradd --system --gid s2o --home-dir "$DATA_ROOT" --shell "$NOLOGIN" --no-create-home s2o
  fi
fi

# 2. Config and data permissions. Existing config contents are never modified.
run install -d -m 0750 -o root -g s2o -- "$CONFIG_DIR"
if (( DRY_RUN )); then
  echo "[dry-run] chown root:s2o $CONFIG && chmod 0640 $CONFIG"
else
  chown root:s2o -- "$CONFIG"
  chmod 0640 -- "$CONFIG"
fi
if [[ ! -f "$CONFIG_DIR/install_id" ]]; then
  if (( DRY_RUN )); then
    echo "[dry-run] generate $CONFIG_DIR/install_id (32 hex chars)"
  else
    old_umask="$(umask)"
    umask 027
    python3 -c 'import secrets; print(secrets.token_hex(16))' >"$CONFIG_DIR/install_id"
    umask "$old_umask"
  fi
fi
for extra in vocab.yaml install_id; do
  extra_path="$CONFIG_DIR/$extra"
  if [[ -f "$extra_path" ]]; then
    if (( DRY_RUN )); then
      echo "[dry-run] chown root:s2o $extra_path && chmod 0640 $extra_path"
    else
      chown root:s2o -- "$extra_path"
      chmod 0640 -- "$extra_path"
    fi
  fi
done

for dir in "$SERVE_ROOT" "$ARCHIVE_DIR" "$QUARANTINE_DIR" "$WORK_DIR" "$(dirname -- "$STATE_DB")" "$VAULT_REPO"; do
  [[ -n "$dir" ]] || continue
  [[ -L "$dir" ]] && die "refusing symlink data path: $dir"
  run install -d -m 0750 -o s2o -g s2o -- "$dir"
  run chown s2o:s2o -- "$dir"
  run chmod 0750 -- "$dir"
done
run install -d -m 0750 -o s2o -g s2o -- "$DATA_ROOT"
run chown s2o:s2o -- "$DATA_ROOT"
run chmod 0750 -- "$DATA_ROOT"
run install -d -m 0700 -o s2o -g s2o -- "$DATA_ROOT/.ssh"
if [[ -e "$STATE_DB" ]]; then
  [[ -L "$STATE_DB" ]] && die "refusing symlink state_db: $STATE_DB"
  run chown s2o:s2o -- "$STATE_DB"
fi
if [[ -n "$VAULT_REPO" && ! -d "$VAULT_REPO/.git" ]]; then
  echo "deploy-center: warning: vault_repo is not a Git repository yet: $VAULT_REPO" >&2
fi

# 3. Build/stage the binary, then validate config as the service user.
TMP_DIR="$(mktemp -d)"
chmod 0755 "$TMP_DIR"
STAGE_BIN="$TMP_DIR/s2o-server"
if [[ -n "$BIN_SRC" ]]; then
  cp -- "$BIN_SRC" "$STAGE_BIN"
  chmod 0755 "$STAGE_BIN"
else
  command -v go >/dev/null 2>&1 || die "go is required unless --bin is supplied"
  if [[ -z "$VERSION" ]]; then
    if git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
      VERSION="$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || true)"
    fi
    [[ -n "$VERSION" ]] || VERSION="dev"
  fi
  [[ "$VERSION" =~ ^[A-Za-z0-9._+~-]+$ ]] || die "version contains unsupported characters: $VERSION"
  echo "deploy-center: building s2o-server (version $VERSION) ..."
  (
    cd -- "$REPO_ROOT"
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o "$STAGE_BIN" ./cmd/s2o-server
  )
fi
[[ -x "$STAGE_BIN" ]] || die "failed to produce executable s2o-server binary"

if id s2o >/dev/null 2>&1 && [[ -d "$SERVE_ROOT" ]] && [[ -r "$CONFIG" ]]; then
  command -v runuser >/dev/null 2>&1 || die "runuser is required to validate config as s2o"
  echo "deploy-center: validating config as s2o ..."
  if ! runuser -u s2o -- env HOME="$DATA_ROOT" "$STAGE_BIN" config-check --config "$CONFIG" >/dev/null; then
    runuser -u s2o -- env HOME="$DATA_ROOT" "$STAGE_BIN" config-check --config "$CONFIG" || true
    die "config-check failed for $CONFIG"
  fi
elif (( DRY_RUN )); then
  echo "[dry-run] skip config-check because user/directories are not present yet"
else
  die "cannot validate config as s2o (user or serve_root missing)"
fi

# 4. Install binary and systemd unit.
UNIT_FILE="$UNIT_SRC"
if [[ "$CONFIG" != "/etc/s2o-server/config.yaml" ]]; then
  python3 - "$UNIT_SRC" "$TMP_DIR/s2o-server.service" "$CONFIG" <<'PY'
import sys

src, dst, config_path = sys.argv[1:4]
with open(src, "r", encoding="utf-8") as fh:
    text = fh.read()
text = text.replace("/etc/s2o-server/config.yaml", config_path)
with open(dst, "w", encoding="utf-8") as fh:
    fh.write(text)
PY
  UNIT_FILE="$TMP_DIR/s2o-server.service"
fi
run install -d -m 0755 -o root -g root -- "$(dirname -- "$BIN_DEST")"
run install -m 0755 -o root -g root -- "$STAGE_BIN" "$BIN_DEST"
run install -d -m 0755 -o root -g root -- "$(dirname -- "$UNIT_DEST")"
run install -m 0644 -o root -g root -- "$UNIT_FILE" "$UNIT_DEST"
run systemctl daemon-reload
run systemctl enable s2o-server.service

if (( NO_RESTART )); then
  echo "deploy-center: service restart skipped (--no-restart)"
else
  run systemctl restart s2o-server.service
  if (( DRY_RUN == 0 )); then
    sleep 2
    if ! systemctl is-active --quiet s2o-server.service; then
      systemctl --no-pager --full status s2o-server.service || true
      journalctl -u s2o-server.service -n 30 --no-pager || true
      die "s2o-server.service is not active after restart"
    fi
    echo "deploy-center: s2o-server.service is active"
  fi
fi

# 5. Install/reload nginx WebDAV config when requested.
if (( SKIP_NGINX )); then
  echo "deploy-center: nginx config skipped (--skip-nginx)"
else
  nginx_dir="$(dirname -- "$NGINX_DEST")"
  [[ -d "$nginx_dir" ]] || die "nginx config directory not found: $nginx_dir (use --skip-nginx if nginx is not used)"
  if (( DRY_RUN )); then
    echo "[dry-run] install -m 0644 $NGINX_SRC $NGINX_DEST"
    echo "[dry-run] docker exec $NGINX_CONTAINER nginx -t && docker exec $NGINX_CONTAINER nginx -s reload"
  else
    command -v docker >/dev/null 2>&1 || die "docker is required for nginx reload (use --skip-nginx if not using webgate)"
    backup_nginx="$TMP_DIR/s2o-webdav.conf.prev"
    had_nginx=0
    if [[ -f "$NGINX_DEST" ]]; then
      cp -- "$NGINX_DEST" "$backup_nginx"
      had_nginx=1
    fi
    restore_nginx() {
      if (( had_nginx )); then
        cp -- "$backup_nginx" "$NGINX_DEST"
      else
        rm -f -- "$NGINX_DEST"
      fi
    }
    install -m 0644 -o root -g root -- "$NGINX_SRC" "$NGINX_DEST"
    if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx -- "$NGINX_CONTAINER"; then
      restore_nginx
      die "nginx container '$NGINX_CONTAINER' is not running (use --skip-nginx or --nginx-container)"
    fi
    if ! docker exec "$NGINX_CONTAINER" nginx -t; then
      restore_nginx
      die "nginx -t failed; restored previous $NGINX_DEST"
    fi
    if ! docker exec "$NGINX_CONTAINER" nginx -s reload; then
      restore_nginx
      die "nginx reload failed; restored previous $NGINX_DEST"
    fi
    echo "deploy-center: nginx config installed and reloaded ($NGINX_CONTAINER)"
  fi
fi

# 6. Non-fatal frpc sanity check: WebDAV must enter nginx:80, not dufs:8790.
if [[ -r "$FRPC_CONFIG" ]]; then
  if python3 - "$FRPC_CONFIG" <<'PY'
import re
import sys

try:
    text = open(sys.argv[1], "r", encoding="utf-8").read()
except OSError:
    sys.exit(1)
blocks = re.split(r"(?m)^\s*\[\[proxies\]\]\s*$", text)
for block in blocks[1:]:
    if re.search(r'(?m)^\s*name\s*=\s*["\']s2o_webdav["\']', block):
        match = re.search(r"(?m)^\s*localPort\s*=\s*(\d+)\s*$", block)
        sys.exit(0 if match and match.group(1) == "80" else 1)
sys.exit(1)
PY
  then
    echo "deploy-center: frpc s2o_webdav -> localPort 80 verified"
  else
    echo "deploy-center: warning: $FRPC_CONFIG does not show s2o_webdav -> localPort 80; verify frpc before going live" >&2
  fi
fi

if (( DRY_RUN )); then
  echo "deploy-center: dry-run complete; no host changes applied"
else
  echo "deploy-center: deployment complete"
fi
