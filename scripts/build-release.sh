#!/usr/bin/env bash
# Build the complete Session2Obsidian release: cross-platform s2o-agent
# packages, Linux s2o-server binaries, deployment scripts, and SHA256SUMS.
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"

VERSION=""
OUT_DIR="dist/release"
AGENT_TARGETS=""
SERVER_TARGETS="linux/amd64,linux/arm64"
CLEAN=0

usage() {
  cat <<'U'
Usage: scripts/build-release.sh [options]

Build a complete release into an output directory:
  - s2o-agent packages for Linux/macOS/Windows (amd64/arm64)
  - s2o-server binaries for Linux (amd64/arm64)
  - s2o-deploy-scripts-<version>.tar.gz with server/agent deploy scripts
  - SHA256SUMS covering all generated artifacts

Options:
  --version VERSION       Version injected into binaries (default: git describe)
  --out-dir DIR           Output directory (default: dist/release)
  --agent-targets LIST    Comma-separated GOOS/GOARCH list for agent
  --server-targets LIST   Comma-separated GOOS/GOARCH list for server
                          (default: linux/amd64,linux/arm64)
  --clean                 Remove the output directory before building
  -h, --help              Show this help
U
}

die() {
  printf 'build-release: error: %s\n' "$*" >&2
  exit 1
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      [[ $# -ge 2 ]] || die "--version requires a value"
      VERSION="$2"
      shift 2
      ;;
    --out-dir)
      [[ $# -ge 2 ]] || die "--out-dir requires a path"
      OUT_DIR="$2"
      shift 2
      ;;
    --agent-targets)
      [[ $# -ge 2 ]] || die "--agent-targets requires a list"
      AGENT_TARGETS="$2"
      shift 2
      ;;
    --server-targets)
      [[ $# -ge 2 ]] || die "--server-targets requires a list"
      SERVER_TARGETS="$2"
      shift 2
      ;;
    --clean)
      CLEAN=1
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

command -v go >/dev/null 2>&1 || die "go is required"
command -v python3 >/dev/null 2>&1 || die "python3 is required"
command -v tar >/dev/null 2>&1 || die "tar is required"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required"

if [[ -z "$VERSION" ]]; then
  if git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    VERSION="$(git -C "$REPO_ROOT" describe --tags --always --dirty 2>/dev/null || true)"
  fi
  [[ -n "$VERSION" ]] || VERSION="dev"
fi
[[ "$VERSION" =~ ^[A-Za-z0-9._+~-]+$ ]] || die "version contains unsupported characters: $VERSION"

if (( CLEAN )); then
  rm -rf -- "$OUT_DIR"
fi
mkdir -p -- "$OUT_DIR"
OUT_DIR="$(cd -- "$OUT_DIR" && pwd)"

agent_args=(--version "$VERSION" --out-dir "$OUT_DIR")
if [[ -n "$AGENT_TARGETS" ]]; then
  agent_args+=(--targets "$AGENT_TARGETS")
fi
"$SCRIPT_DIR/build-agent-release.sh" "${agent_args[@]}"

stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT
generated=()
agent_targets="${AGENT_TARGETS:-linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64,windows/arm64}"
IFS=',' read -r -a RAW_AGENT_TARGETS <<< "$agent_targets"
for raw in "${RAW_AGENT_TARGETS[@]}"; do
  target="${raw//[[:space:]]/}"
  [[ -n "$target" ]] || continue
  [[ "$target" =~ ^[a-z0-9]+/[a-z0-9]+$ ]] || die "invalid agent target (want GOOS/GOARCH): $raw"
  goos="${target%/*}"
  goarch="${target#*/}"
  name="s2o-agent-${goos}-${goarch}"
  if [[ "$goos" == "windows" ]]; then
    generated+=("$name.exe" "$name.zip")
  else
    generated+=("$name" "$name.tar.gz")
  fi
done

IFS=',' read -r -a RAW_SERVER_TARGETS <<< "$SERVER_TARGETS"
for raw in "${RAW_SERVER_TARGETS[@]}"; do
  target="${raw//[[:space:]]/}"
  [[ -n "$target" ]] || continue
  [[ "$target" =~ ^[a-z0-9]+/[a-z0-9]+$ ]] || die "invalid server target (want GOOS/GOARCH): $raw"
  goos="${target%/*}"
  goarch="${target#*/}"
  name="s2o-server-${goos}-${goarch}"
  pkg_dir="$stage/$name"
  mkdir -p "$pkg_dir"
  echo "building $name (version $VERSION) ..."
  (
    cd -- "$REPO_ROOT"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
      go build -trimpath -ldflags="-s -w -X main.version=$VERSION" \
      -o "$pkg_dir/s2o-server" ./cmd/s2o-server
  )
  cp "$REPO_ROOT/deploy/systemd/s2o-server.service" "$pkg_dir/s2o-server.service"
  printf '%s\n' "$VERSION" >"$pkg_dir/VERSION"
  tar -czf "$stage/$name.tar.gz" -C "$stage" "$name"
  cp "$pkg_dir/s2o-server" "$OUT_DIR/$name"
  cp "$stage/$name.tar.gz" "$OUT_DIR/$name.tar.gz"
  generated+=("$name" "$name.tar.gz")
done

# Deploy scripts package (repo-relative layout so deploy-center.sh can find
# deploy/systemd and deploy/nginx when extracted).
deploy_name="s2o-deploy-scripts-${VERSION}"
deploy_dir="$stage/$deploy_name"
mkdir -p "$deploy_dir/scripts" "$deploy_dir/deploy/systemd" "$deploy_dir/deploy/nginx" "$deploy_dir/deploy/agent"
for file in \
  scripts/deploy-center.sh \
  scripts/deploy-server.sh \
  scripts/deploy-agent.sh \
  deploy/systemd/s2o-server.service \
  deploy/nginx/s2o-webdav.conf \
  deploy/agent/config.example.yaml \
  deploy/agent/README.txt \
  deploy/README.md; do
  cp "$REPO_ROOT/$file" "$deploy_dir/$file"
done
tar -czf "$OUT_DIR/$deploy_name.tar.gz" -C "$stage" "$deploy_name"
generated+=("$deploy_name.tar.gz")

(
  cd "$OUT_DIR"
  rm -f SHA256SUMS
  : >SHA256SUMS
  for name in "${generated[@]}"; do
    [[ -f "$name" ]] || die "missing generated artifact: $name"
    sha256sum "$name" >>SHA256SUMS
  done
  LC_ALL=C sort -k2 SHA256SUMS -o SHA256SUMS
  sha256sum -c SHA256SUMS >/dev/null
)

echo "version: $VERSION"
echo "artifacts: $OUT_DIR"
echo "checksums: $OUT_DIR/SHA256SUMS"
ls -lh "$OUT_DIR"
