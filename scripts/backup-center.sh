#!/usr/bin/env bash
# Backup center-server state for session2obesidian.
# Uses SQLite's online backup API, then archives archive_dir and vault_repo.
set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

CONFIG="${S2O_SERVER_CONFIG:-/etc/s2o-server/config.yaml}"
OUT_ROOT="${S2O_BACKUP_ROOT:-}"
KEEP="${S2O_BACKUP_KEEP:-5}"
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: scripts/backup-center.sh [options]

Backup the center server's SQLite state, archive_dir and vault_repo.
The backup directory contains state.db, archive.tar.gz, vault.tar.gz,
config.yaml, MANIFEST.txt and SHA256SUMS. Set umask 077; keep backups private.

Options:
  -c, --config PATH      server config.yaml (default: $S2O_SERVER_CONFIG or /etc/s2o-server/config.yaml)
  -o, --output-dir DIR   backup parent directory (default: <dirname(state_db)>/backups)
  -k, --keep N           keep the newest N backup-* directories (default 5, minimum 1)
      --dry-run          print what would be backed up; do not create files
  -h, --help             show this help
EOF
}

die() {
  printf 'backup-center: error: %s\n' "$*" >&2
  exit 1
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    -c|--config)
      [[ $# -ge 2 ]] || die "--config requires a path"
      CONFIG="$2"
      shift 2
      ;;
    -o|--output-dir)
      [[ $# -ge 2 ]] || die "--output-dir requires a path"
      OUT_ROOT="$2"
      shift 2
      ;;
    -k|--keep)
      [[ $# -ge 2 ]] || die "--keep requires a number"
      KEEP="$2"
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
      die "unknown argument: $1"
      ;;
  esac
done

[[ "$KEEP" =~ ^[0-9]+$ ]] && (( KEEP >= 1 )) || die "--keep must be an integer >= 1"
command -v python3 >/dev/null 2>&1 || die "python3 is required"
[[ -r "$CONFIG" ]] || die "config is not readable: $CONFIG"

PARSE_TMP="$(mktemp)"
trap 'rm -f "$PARSE_TMP"' EXIT

if ! python3 - "$CONFIG" >"$PARSE_TMP" <<'PY'
import os
import sys

try:
    import yaml
except Exception as exc:
    sys.exit(f"PyYAML is required to read config: {exc}")

path = sys.argv[1]
try:
    with open(path, "r", encoding="utf-8") as fh:
        cfg = yaml.safe_load(fh) or {}
except Exception as exc:
    sys.exit(f"cannot read config {path}: {exc}")

if not isinstance(cfg, dict):
    sys.exit("config root must be a mapping")

values = []
for key in ("state_db", "archive_dir", "vault_repo"):
    value = cfg.get(key)
    if not isinstance(value, str) or not value.strip():
        sys.exit(f"config {key} must be a non-empty path")
    value = value.strip()
    if not os.path.isabs(value):
        sys.exit(f"config {key} must be an absolute path: {value}")
    values.append(value)

for value in values:
    sys.stdout.write(value)
    sys.stdout.write("\0")
PY
then
  die "failed to parse config: $CONFIG"
fi

mapfile -d '' -t CFG_VALUES < "$PARSE_TMP"
rm -f "$PARSE_TMP"
trap - EXIT

[[ ${#CFG_VALUES[@]} -eq 3 ]] || die "failed to parse state_db/archive_dir/vault_repo from $CONFIG"
STATE_DB="${CFG_VALUES[0]}"
ARCHIVE_DIR="${CFG_VALUES[1]}"
VAULT_REPO="${CFG_VALUES[2]}"

[[ -f "$STATE_DB" ]] || die "state_db is missing: $STATE_DB"
[[ -d "$ARCHIVE_DIR" ]] || die "archive_dir is missing: $ARCHIVE_DIR"
[[ -d "$VAULT_REPO" ]] || die "vault_repo is missing: $VAULT_REPO"

if [[ -z "$OUT_ROOT" ]]; then
  OUT_ROOT="$(dirname "$STATE_DB")/backups"
fi
mkdir -p "$OUT_ROOT" 2>/dev/null || {
  if [[ "$DRY_RUN" -eq 1 ]]; then
    : # dry-run may run without permission to create the default directory
  else
    die "cannot create output directory: $OUT_ROOT"
  fi
}

BASE_NAME="backup-$(date +%Y%m%d-%H%M%S)"
BACKUP_DIR="$OUT_ROOT/$BASE_NAME"
if [[ -e "$BACKUP_DIR" ]]; then
  BACKUP_DIR="$OUT_ROOT/${BASE_NAME}-$$"
fi

if [[ "$DRY_RUN" -eq 1 ]]; then
  printf 'would create: %s\n' "$BACKUP_DIR"
  printf '  state_db:    %s\n' "$STATE_DB"
  printf '  archive_dir: %s\n' "$ARCHIVE_DIR"
  printf '  vault_repo:  %s\n' "$VAULT_REPO"
  printf '  keep:        %s\n' "$KEEP"
  exit 0
fi

umask 077
mkdir -p "$OUT_ROOT"
chmod 700 "$OUT_ROOT"

TMP_DIR="$(mktemp -d "$OUT_ROOT/.backup-XXXXXX")"
cleanup() {
  if [[ -n "${TMP_DIR:-}" && -d "$TMP_DIR" ]]; then
    rm -rf -- "$TMP_DIR"
  fi
}
trap cleanup EXIT

# SQLite online backup: consistent even while the service has the DB open.
python3 - "$STATE_DB" "$TMP_DIR/state.db" <<'PY'
import sqlite3
import sys

source_path, dest_path = sys.argv[1], sys.argv[2]
src = sqlite3.connect(source_path, timeout=30)
src.execute("PRAGMA busy_timeout = 30000")
dst = sqlite3.connect(dest_path)
try:
    with dst:
        src.backup(dst)
finally:
    dst.close()
    src.close()
PY

ARCHIVE_PARENT="$(dirname "$ARCHIVE_DIR")"
ARCHIVE_BASE="$(basename "$ARCHIVE_DIR")"
tar -C "$ARCHIVE_PARENT" -czf "$TMP_DIR/archive.tar.gz" -- "$ARCHIVE_BASE"

VAULT_PARENT="$(dirname "$VAULT_REPO")"
VAULT_BASE="$(basename "$VAULT_REPO")"
if git --no-optional-locks -c safe.directory="$VAULT_REPO" -C "$VAULT_REPO" rev-parse HEAD >"$TMP_DIR/vault-head.txt" 2>/dev/null; then
  # --no-optional-locks prevents root from refreshing .git/index and changing its ownership.
  git --no-optional-locks -c safe.directory="$VAULT_REPO" -C "$VAULT_REPO" status --porcelain >"$TMP_DIR/vault-status.txt" 2>/dev/null || true
else
  printf 'not-a-git-repo\n' >"$TMP_DIR/vault-head.txt"
fi
tar -C "$VAULT_PARENT" -czf "$TMP_DIR/vault.tar.gz" -- "$VAULT_BASE"

install -m 600 "$CONFIG" "$TMP_DIR/config.yaml"

{
  printf 'created_at=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf 'state_db=%s\n' "$STATE_DB"
  printf 'archive_dir=%s\n' "$ARCHIVE_DIR"
  printf 'vault_repo=%s\n' "$VAULT_REPO"
} >"$TMP_DIR/MANIFEST.txt"

(
  cd "$TMP_DIR"
  find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\n' | LC_ALL=C sort | while IFS= read -r name; do
    sha256sum -- "$name"
  done > SHA256SUMS
)

chmod 700 "$TMP_DIR"
mv -- "$TMP_DIR" "$BACKUP_DIR"
TMP_DIR=""
trap - EXIT

# Keep the newest N completed backup-* directories.
mapfile -t OLD_BACKUPS < <(
  find "$OUT_ROOT" -mindepth 1 -maxdepth 1 -type d -name 'backup-*' -printf '%T@ %p\n' \
    | LC_ALL=C sort -nr \
    | cut -d' ' -f2-
)
for ((i = KEEP; i < ${#OLD_BACKUPS[@]}; i++)); do
  rm -rf -- "${OLD_BACKUPS[$i]}"
done

printf 'backup: %s\n' "$BACKUP_DIR"
ls -lh "$BACKUP_DIR"
