#!/usr/bin/env bash
# Deploy or update s2o-agent on this host or on a remote host over SSH.
# Builds the agent (or installs --bin), validates config, performs a dry-run,
# and installs the user scheduler unless --no-schedule is given.
set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"

CONFIG=""
INSTALL_DIR=""
HOST=""
BIN_SRC=""
VERSION=""
INTERVAL=5
NO_SCHEDULE=0
DRY_RUN=0
TMP_DIR=""

usage() {
  cat <<'U'
Usage: scripts/deploy-agent.sh [options]

Build/install and validate s2o-agent on the current host, or deploy it to a
remote host via SSH. Existing config/token files are never overwritten.

Options:
  --host USER@HOST       Deploy to a remote host via ssh/scp
  -c, --config PATH      Agent config path on the target
                         (default: ~/.config/s2o-agent/config.yaml)
      --bin PATH         Install an existing s2o-agent binary instead of building
      --install-dir DIR  Target binary directory (default: ~/.local/bin)
      --interval MIN     Schedule check interval in minutes (default: 5)
      --no-schedule      Skip schedule install/status
      --version VERSION  Version injected when building (default: git describe)
      --dry-run          Print actions without modifying the target
  -h, --help             Show this help

The target must already have a valid config and token file; this script does
not generate or copy secrets.
U
}

die() {
  printf 'deploy-agent: error: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  if [[ -n "$TMP_DIR" && -d "$TMP_DIR" ]]; then
    rm -rf -- "$TMP_DIR"
  fi
}
trap cleanup EXIT

while [[ $# -gt 0 ]]; do
  case "$1" in
    --host)
      [[ $# -ge 2 ]] || die "--host requires USER@HOST"
      HOST="$2"
      shift 2
      ;;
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
    --install-dir)
      [[ $# -ge 2 ]] || die "--install-dir requires a path"
      INSTALL_DIR="$2"
      shift 2
      ;;
    --interval)
      [[ $# -ge 2 ]] || die "--interval requires a number of minutes"
      INTERVAL="$2"
      shift 2
      ;;
    --no-schedule)
      NO_SCHEDULE=1
      shift
      ;;
    --version)
      [[ $# -ge 2 ]] || die "--version requires a value"
      VERSION="$2"
      shift 2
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

[[ "$INTERVAL" =~ ^[0-9]+$ ]] || die "--interval must be an integer"
(( INTERVAL >= 1 && INTERVAL <= 1440 )) || die "--interval must be between 1 and 1440"

if [[ -n "$HOST" ]]; then
  command -v ssh >/dev/null 2>&1 || die "ssh is required for --host"
  command -v scp >/dev/null 2>&1 || die "scp is required for --host"
fi

if [[ -n "$BIN_SRC" ]]; then
  [[ -f "$BIN_SRC" ]] || die "binary not found: $BIN_SRC"
  [[ -x "$BIN_SRC" ]] || die "binary is not executable: $BIN_SRC"
  BIN_PATH="$BIN_SRC"
else
  command -v go >/dev/null 2>&1 || die "go is required unless --bin is supplied"
  if [[ -z "$VERSION" ]]; then
    if git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
      VERSION="$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || true)"
    fi
    [[ -n "$VERSION" ]] || VERSION="dev"
  fi
  [[ "$VERSION" =~ ^[A-Za-z0-9._+~-]+$ ]] || die "version contains unsupported characters: $VERSION"

  goos=""
  goarch=""
  if [[ -n "$HOST" ]]; then
    remote_uname="$(ssh "$HOST" 'uname -s; uname -m' 2>/dev/null)" || die "cannot query remote platform: $HOST"
    os_name="$(printf '%s\n' "$remote_uname" | sed -n '1p' | tr '[:upper:]' '[:lower:]')"
    arch_name="$(printf '%s\n' "$remote_uname" | sed -n '2p' | tr '[:upper:]' '[:lower:]')"
    case "$os_name" in
      linux) goos="linux" ;;
      darwin) goos="darwin" ;;
      mingw*|msys*|cygwin*|windows*) goos="windows" ;;
      *) die "unsupported remote OS: $os_name" ;;
    esac
    case "$arch_name" in
      x86_64|amd64) goarch="amd64" ;;
      aarch64|arm64) goarch="arm64" ;;
      *) die "unsupported remote architecture: $arch_name" ;;
    esac
  else
    goos="$(go env GOOS)"
    goarch="$(go env GOARCH)"
  fi

  TMP_DIR="$(mktemp -d)"
  BIN_PATH="$TMP_DIR/s2o-agent"
  if [[ "$goos" == "windows" ]]; then
    BIN_PATH="$TMP_DIR/s2o-agent.exe"
  fi
  echo "deploy-agent: building s2o-agent for $goos/$goarch (version $VERSION) ..."
  (
    cd -- "$REPO_ROOT"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -ldflags="-s -w -X main.version=$VERSION" \
      -o "$BIN_PATH" ./cmd/s2o-agent
  )
fi

if [[ -z "$HOST" ]]; then
  config="${CONFIG:-$HOME/.config/s2o-agent/config.yaml}"
  install_dir="${INSTALL_DIR:-$HOME/.local/bin}"
  [[ -f "$config" ]] || die "config not found: $config"
  if (( DRY_RUN )); then
    echo "[dry-run] install -m 0755 $BIN_PATH $install_dir/s2o-agent"
    echo "[dry-run] $install_dir/s2o-agent config-check --config $config"
    echo "[dry-run] $install_dir/s2o-agent run --config $config --dry-run"
    if (( NO_SCHEDULE == 0 )); then
      echo "[dry-run] $install_dir/s2o-agent schedule install --config $config --interval $INTERVAL --apply"
      echo "[dry-run] $install_dir/s2o-agent schedule status --config $config"
    fi
    exit 0
  fi
  install -d -m 0755 -- "$install_dir"
  if [[ -e "$install_dir/s2o-agent" ]]; then
    backup="$install_dir/s2o-agent.bak.$(date +%Y%m%d%H%M%S)"
    cp -a -- "$install_dir/s2o-agent" "$backup"
    echo "deploy-agent: backup=$backup"
  fi
  install -m 0755 -- "$BIN_PATH" "$install_dir/s2o-agent"
  "$install_dir/s2o-agent" config-check --config "$config"
  "$install_dir/s2o-agent" run --config "$config" --dry-run
  if (( NO_SCHEDULE == 0 )); then
    "$install_dir/s2o-agent" schedule install --config "$config" --interval "$INTERVAL" --apply
    "$install_dir/s2o-agent" schedule status --config "$config"
  fi
  echo "deploy-agent: installed $install_dir/s2o-agent"
  if [[ "$(uname -s)" == "Linux" ]]; then
    echo "deploy-agent: note: on headless Linux enable linger once: loginctl enable-linger \"$USER\""
  fi
  exit 0
fi

# Remote deployment. Empty paths are sent as "-" (SSH drops empty argv
# elements), and all arguments are shell-quoted for the remote shell.
remote_config="${CONFIG:--}"
remote_install="${INSTALL_DIR:--}"
if (( DRY_RUN )); then
  remote_cmd="bash -s -- $(printf '%q ' "$remote_config" "$remote_install" "$INTERVAL" "$NO_SCHEDULE")"
  ssh "$HOST" "$remote_cmd" <<'REMOTE'
set -eu
config="${1:--}"
install_dir="${2:--}"
interval="$3"
no_schedule="$4"
[ "$config" != "-" ] || config="$HOME/.config/s2o-agent/config.yaml"
[ "$install_dir" != "-" ] || install_dir="$HOME/.local/bin"
if [ ! -f "$config" ]; then
  echo "deploy-agent: error: config not found: $config" >&2
  exit 1
fi
echo "[dry-run] install binary -> $install_dir/s2o-agent"
echo "[dry-run] $install_dir/s2o-agent config-check --config $config"
echo "[dry-run] $install_dir/s2o-agent run --config $config --dry-run"
if [ "$no_schedule" = "0" ]; then
  echo "[dry-run] $install_dir/s2o-agent schedule install --config $config --interval $interval --apply"
  echo "[dry-run] $install_dir/s2o-agent schedule status --config $config"
fi
REMOTE
  exit 0
fi

remote_tmp="/tmp/s2o-agent-deploy-$$-$(date +%s)"
scp -q -- "$BIN_PATH" "$HOST:$remote_tmp"
remote_cmd="bash -s -- $(printf '%q ' "$remote_config" "$remote_install" "$INTERVAL" "$NO_SCHEDULE" "$remote_tmp")"
ssh "$HOST" "$remote_cmd" <<'REMOTE'
set -eu
config="${1:--}"
install_dir="${2:--}"
interval="$3"
no_schedule="$4"
tmpbin="$5"
trap 'rm -f -- "$tmpbin"' EXIT
[ "$config" != "-" ] || config="$HOME/.config/s2o-agent/config.yaml"
[ "$install_dir" != "-" ] || install_dir="$HOME/.local/bin"
if [ ! -f "$config" ]; then
  echo "deploy-agent: error: config not found: $config" >&2
  exit 1
fi
mkdir -p -- "$install_dir"
if [ -e "$install_dir/s2o-agent" ]; then
  backup="$install_dir/s2o-agent.bak.$(date +%Y%m%d%H%M%S)"
  cp -a -- "$install_dir/s2o-agent" "$backup"
  echo "deploy-agent: backup=$backup"
fi
install -m 0755 -- "$tmpbin" "$install_dir/s2o-agent"
"$install_dir/s2o-agent" config-check --config "$config"
"$install_dir/s2o-agent" run --config "$config" --dry-run
if [ "$no_schedule" = "0" ]; then
  "$install_dir/s2o-agent" schedule install --config "$config" --interval "$interval" --apply
  "$install_dir/s2o-agent" schedule status --config "$config"
fi
echo "deploy-agent: installed $install_dir/s2o-agent"
REMOTE
echo "deploy-agent: remote deployment complete ($HOST)"
