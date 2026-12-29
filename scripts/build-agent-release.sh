#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
out_dir="${1:-dist/release}"

if ! command -v go >/dev/null 2>&1; then
  echo "s2o release: go is required" >&2
  exit 1
fi
if ! command -v python3 >/dev/null 2>&1; then
  echo "s2o release: python3 is required for Windows zip packaging" >&2
  exit 1
fi

mkdir -p "$out_dir"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

targets=(
  "linux/amd64"
  "linux/arm64"
  "darwin/amd64"
  "darwin/arm64"
  "windows/amd64"
  "windows/arm64"
)

generated=()
for target in "${targets[@]}"; do
  goos="${target%/*}"
  goarch="${target#*/}"
  name="s2o-agent-${goos}-${goarch}"
  bin_name="s2o-agent"
  if [ "$goos" = "windows" ]; then
    bin_name="s2o-agent.exe"
  fi
  binary="$stage/$bin_name"
  echo "building $name ..."
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags="-s -w" -o "$binary" ./cmd/s2o-agent

  if [ "$goos" = "windows" ]; then
    archive_name="${name}.zip"
    python3 - "$binary" "$stage/$archive_name" <<'PY'
import os, sys, zipfile
src, dst = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(dst, "w", compression=zipfile.ZIP_DEFLATED) as z:
    z.write(src, arcname=os.path.basename(src))
PY
    raw_name="${name}.exe"
  else
    archive_name="${name}.tar.gz"
    tar -czf "$stage/$archive_name" -C "$stage" "$bin_name"
    raw_name="$name"
  fi

  cp "$binary" "$out_dir/$raw_name"
  cp "$stage/$archive_name" "$out_dir/$archive_name"
  generated+=("$raw_name" "$archive_name")
done

(
  cd "$out_dir"
  sha256sum "${generated[@]}" > SHA256SUMS
)

echo "artifacts: $out_dir"
ls -lh "$out_dir"
