#!/usr/bin/env bash
# Build cross-platform s2o-agent release packages.
set -euo pipefail

cd "$(dirname "$0")/.."

usage() {
  cat <<'EOF'
Usage: scripts/build-agent-release.sh [options] [out-dir]

Build s2o-agent for Linux/macOS/Windows (amd64/arm64), package each target
with config.example.yaml + README.txt + VERSION, and write SHA256SUMS.

Options:
  --version VERSION     Version injected into the binary (default: $S2O_AGENT_VERSION,
                        else `git describe --tags --always --dirty`, else "dev")
  --out-dir DIR         Output directory (default: dist/release; a positional
                        out-dir is also accepted for backward compatibility)
  --targets LIST        Comma-separated GOOS/GOARCH list
                        (default: linux/amd64,linux/arm64,darwin/amd64,
                        darwin/arm64,windows/amd64,windows/arm64)
  -h, --help            Show this help

Environment:
  S2O_AGENT_VERSION, S2O_AGENT_TARGETS

Each archive contains a top-level s2o-agent-<os>-<arch>/ directory with the
binary, config.example.yaml, README.txt and VERSION. Raw binaries are also
copied to the output directory for direct downloads; SHA256SUMS covers both
raw binaries and archives.
EOF
}

die() {
  printf 'build-agent-release: error: %s\n' "$*" >&2
  exit 1
}

VERSION="${S2O_AGENT_VERSION:-}"
TARGETS="${S2O_AGENT_TARGETS:-}"
OUT_DIR="dist/release"
POS_OUT_SEEN=0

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
    --targets)
      [[ $# -ge 2 ]] || die "--targets requires a comma-separated GOOS/GOARCH list"
      TARGETS="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    -*)
      die "unknown option: $1"
      ;;
    *)
      (( POS_OUT_SEEN == 0 )) || die "unexpected positional argument: $1"
      OUT_DIR="$1"
      POS_OUT_SEEN=1
      shift
      ;;
  esac
done

if [[ -z "$VERSION" ]]; then
  if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    VERSION="$(git describe --tags --always --dirty 2>/dev/null || true)"
  fi
  [[ -n "$VERSION" ]] || VERSION="dev"
fi
[[ "$VERSION" =~ ^[A-Za-z0-9._+~-]+$ ]] || die "version contains unsupported characters: $VERSION"

command -v go >/dev/null 2>&1 || die "go is required"
command -v python3 >/dev/null 2>&1 || die "python3 is required"
command -v tar >/dev/null 2>&1 || die "tar is required"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required"
[[ -f deploy/agent/config.example.yaml ]] || die "missing deploy/agent/config.example.yaml"
[[ -f deploy/agent/README.txt ]] || die "missing deploy/agent/README.txt"

if [[ -z "$TARGETS" ]]; then
  TARGETS="linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64,windows/arm64"
fi
IFS=',' read -r -a RAW_TARGETS <<< "$TARGETS"
targets=()
for raw in "${RAW_TARGETS[@]}"; do
  target="${raw//[[:space:]]/}"
  [[ -n "$target" ]] || continue
  [[ "$target" =~ ^[a-z0-9]+/[a-z0-9]+$ ]] || die "invalid target (want GOOS/GOARCH): $raw"
  targets+=("$target")
done
[[ ${#targets[@]} -gt 0 ]] || die "no build targets selected"

mkdir -p "$OUT_DIR"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

generated=()
for target in "${targets[@]}"; do
  goos="${target%/*}"
  goarch="${target#*/}"
  name="s2o-agent-${goos}-${goarch}"
  pkg_dir="$stage/$name"
  bin_name="s2o-agent"
  if [[ "$goos" == "windows" ]]; then
    bin_name="s2o-agent.exe"
  fi
  echo "building $name (version $VERSION) ..."
  mkdir -p "$pkg_dir"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" \
    -o "$pkg_dir/$bin_name" ./cmd/s2o-agent

  cp deploy/agent/config.example.yaml "$pkg_dir/config.example.yaml"
  cp deploy/agent/README.txt "$pkg_dir/README.txt"
  printf '%s\n' "$VERSION" >"$pkg_dir/VERSION"

  if [[ "$goos" == "windows" ]]; then
    archive_name="${name}.zip"
    python3 - "$stage" "$pkg_dir" "$stage/$archive_name" <<'PY'
import os
import sys
import zipfile

stage, pkg_dir, dst = sys.argv[1], sys.argv[2], sys.argv[3]
with zipfile.ZipFile(dst, "w", compression=zipfile.ZIP_DEFLATED) as zf:
    for dirpath, dirnames, filenames in os.walk(pkg_dir):
        dirnames.sort()
        filenames.sort()
        for filename in filenames:
            full = os.path.join(dirpath, filename)
            arcname = os.path.relpath(full, stage).replace(os.sep, "/")
            zf.write(full, arcname=arcname)
PY
    raw_name="${name}.exe"
  else
    archive_name="${name}.tar.gz"
    tar -czf "$stage/$archive_name" -C "$stage" "$name"
    raw_name="$name"
  fi

  cp "$pkg_dir/$bin_name" "$OUT_DIR/$raw_name"
  cp "$stage/$archive_name" "$OUT_DIR/$archive_name"
  generated+=("$raw_name" "$archive_name")
done

(
  cd "$OUT_DIR"
  sha256sum "${generated[@]}" | LC_ALL=C sort -k2 > SHA256SUMS
  sha256sum -c SHA256SUMS >/dev/null
)

echo "version: $VERSION"
echo "artifacts: $OUT_DIR"
echo "checksums: $OUT_DIR/SHA256SUMS"
ls -lh "$OUT_DIR"
