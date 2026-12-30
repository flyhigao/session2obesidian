#!/usr/bin/env bash
# Rebuild the center-server state DB and vault derived notes from archived
# agent bundles. Intended for test environments where full rebuilds are common.
set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd -- "$SCRIPT_DIR/.." && pwd)

CONFIG=${S2O_SERVER_CONFIG:-/etc/s2o-server/config.yaml}
BIN=${S2O_SERVER_BIN:-$REPO_ROOT/bin/s2o-server}
DEVICE=""
BUNDLE=""
DO_BACKUP=1
KEEP_BACKUPS=${S2O_REBUILD_KEEP_BACKUPS:-5}
ALLOW_MISSING_KEY=0
NO_TITLE_MODEL=0
DRY_RUN=0

usage() {
  cat <<EOF
Usage: scripts/rebuild-center.sh [options]

Rebuild the center-server state database, raw-sessions, and project notes from
archived agent bundles, then publish the rebuilt managed notes to Git.

Options:
  -c, --config <path>      Server config path (default: $CONFIG)
      --bin <path>         s2o-server binary (default: $BIN)
      --device <id>        Rebuild only bundles archived for this device
      --bundle <path>      Rebuild from one explicit archived bundle
      --keep-backups <n>   Keep the newest n backup directories (default: 5)
      --no-backup          Do not create a backup before rebuilding
      --allow-missing-key  Allow missing title-model API key env var (uses local fallback titles)
      --no-title-model     Do not call the title model; use local fallback titles
      --dry-run            Print the plan and exit without changing anything
  -h, --help               Show this help

Environment:
  S2O_SERVER_CONFIG, S2O_SERVER_BIN, S2O_REBUILD_KEEP_BACKUPS, S2O_BACKUP_ROOT
EOF
}

die() {
  echo "s2o-rebuild: $*" >&2
  exit 1
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    -c|--config)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      CONFIG=$2
      shift 2
      ;;
    --bin)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      BIN=$2
      shift 2
      ;;
    --device)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      DEVICE=$2
      shift 2
      ;;
    --bundle)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      BUNDLE=$2
      shift 2
      ;;
    --keep-backups)
      [[ $# -ge 2 ]] || die "$1 requires a value"
      KEEP_BACKUPS=$2
      shift 2
      ;;
    --no-backup)
      DO_BACKUP=0
      shift
      ;;
    --allow-missing-key)
      ALLOW_MISSING_KEY=1
      shift
      ;;
    --no-title-model)
      NO_TITLE_MODEL=1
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
      die "unknown option: $1"
      ;;
  esac
done

[[ "$KEEP_BACKUPS" =~ ^[0-9]+$ ]] || die "--keep-backups must be a non-negative integer"
[[ -r "$CONFIG" ]] || die "config not readable: $CONFIG"
[[ -x "$BIN" ]] || die "s2o-server binary not executable: $BIN"
command -v python3 >/dev/null 2>&1 || die "python3 is required"

TITLE_SEED=$(mktemp "${TMPDIR:-/tmp}/s2o-rebuild-titles.XXXXXX.json")
TMP_CONFIG=""
HELPER_DIR=""
cleanup() {
  [[ -n "${TITLE_SEED:-}" ]] && rm -f -- "$TITLE_SEED"
  [[ -n "${TMP_CONFIG:-}" ]] && rm -f -- "$TMP_CONFIG"
  if [[ -n "${HELPER_DIR:-}" && -d "$HELPER_DIR" ]]; then
    rm -rf -- "$HELPER_DIR"
  fi
}
trap cleanup EXIT

# Load the server config paths. PyYAML is used only here so the script does not
# duplicate the Go YAML schema.
eval "$(python3 - "$CONFIG" <<'PY'
import shlex
import sys
import yaml

path = sys.argv[1]
with open(path, "r", encoding="utf-8") as fh:
    cfg = yaml.safe_load(fh) or {}

vault = str(cfg.get("vault_repo") or "")
raw = str(cfg.get("raw_sessions_dir") or "raw-sessions").strip("/") or "raw-sessions"
state_db = str(cfg.get("state_db") or "")
archive_dir = str(cfg.get("archive_dir") or "")
serve_root = str(cfg.get("serve_root") or "")
work_dir = str(cfg.get("work_dir") or "")

projects = cfg.get("projects") or []
project_notes = []
for project in projects:
    name = str(project.get("name") or "")
    note = str(project.get("project_note") or "")
    if not note:
        note = "02-Projects/" + name + ".md"
    note = note.lstrip("/")
    if note:
        project_notes.append(note)

git = cfg.get("git") or {}
title_model = cfg.get("title_model") or {}
taxonomy = cfg.get("taxonomy") or {}

def emit(name, value):
    print(f"{name}={shlex.quote(str(value))}")

emit("VAULT_REPO", vault)
emit("RAW_REL", raw)
emit("STATE_DB", state_db)
emit("ARCHIVE_DIR", archive_dir)
emit("SERVE_ROOT", serve_root)
emit("WORK_DIR", work_dir)
emit("GIT_REMOTE", str(git.get("remote") or "origin"))
emit("GIT_BRANCH", str(git.get("branch") or "main"))
emit("GIT_USER_NAME", str(git.get("user_name") or "s2o-server"))
emit("GIT_USER_EMAIL", str(git.get("user_email") or "s2o-server@localhost"))
emit("TITLE_KEY_ENV", str(title_model.get("api_key_env") or ""))
emit("TAXONOMY_ENABLED", "1" if taxonomy.get("enabled") else "0")
print("PROJECT_NOTES=(" + " ".join(shlex.quote(n) for n in project_notes) + ")")
PY
)"

[[ -n "$VAULT_REPO" ]] || die "vault_repo is missing in config"
[[ -n "$RAW_REL" ]] || die "raw_sessions_dir is missing in config"
[[ -n "$STATE_DB" ]] || die "state_db is missing in config"
[[ -n "$ARCHIVE_DIR" ]] || die "archive_dir is missing in config"
[[ -n "$SERVE_ROOT" ]] || die "serve_root is missing in config"
[[ -n "$WORK_DIR" ]] || die "work_dir is missing in config"
[[ "$RAW_REL" != /* && "$RAW_REL" != *".."* ]] || die "unsafe raw_sessions_dir: $RAW_REL"
[[ "$WORK_DIR" != "/" ]] || die "refusing to clear work_dir=/"
for note in "${PROJECT_NOTES[@]}"; do
  [[ "$note" != /* && "$note" != *".."* ]] || die "unsafe project note path: $note"
done

"$BIN" config-check --config "$CONFIG" --json >/dev/null || die "config check failed"

if [[ -n "$TITLE_KEY_ENV" && -z "${!TITLE_KEY_ENV:-}" ]]; then
  if [[ "$ALLOW_MISSING_KEY" -eq 1 ]]; then
    echo "warning: $TITLE_KEY_ENV is not set; using local fallback titles" >&2
    NO_TITLE_MODEL=1
  else
    die "$TITLE_KEY_ENV is not set (export it or pass --allow-missing-key)"
  fi
fi
if [[ "$NO_TITLE_MODEL" -eq 1 ]]; then
  TMP_CONFIG=$(mktemp "$(dirname -- "$CONFIG")/.s2o-rebuild-config.XXXXXX.yaml")
  python3 - "$CONFIG" "$TMP_CONFIG" <<'PY'
import sys
import yaml

with open(sys.argv[1], "r", encoding="utf-8") as fh:
    cfg = yaml.safe_load(fh) or {}
cfg.pop("title_model", None)
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    yaml.safe_dump(cfg, fh, sort_keys=False)
PY
  CONFIG=$TMP_CONFIG
fi

running=$(pgrep -af 's2o-server[[:space:]]+(run|ingest|process)' || true)
if [[ -n "$running" ]]; then
  echo "s2o-rebuild: server process is running; stop it first:" >&2
  echo "$running" >&2
  exit 1
fi

# Collect archived bundles in chronological order. All bundles are replayable
# because the state DB is recreated from scratch.
ARCHIVE_BUNDLES=()
if [[ -n "$BUNDLE" ]]; then
  [[ -f "$BUNDLE" ]] || die "bundle not found: $BUNDLE"
  bundle_device=$(basename "$(dirname -- "$BUNDLE")")
  [[ "$bundle_device" != "bundles" ]] || die "--bundle must live under <archive>/bundles/<device>/"
  if [[ -n "$DEVICE" && "$DEVICE" != "$bundle_device" ]]; then
    die "--bundle belongs to device $bundle_device, not $DEVICE"
  fi
  DEVICE=$bundle_device
  ARCHIVE_BUNDLES+=("$BUNDLE")
else
  mapfile -t ARCHIVE_BUNDLES < <(python3 - "$ARCHIVE_DIR/bundles" "$DEVICE" <<'PY'
import glob
import os
import sys

root = sys.argv[1]
device = sys.argv[2]
if device:
    paths = glob.glob(os.path.join(root, device, "*.tar.gz"))
else:
    paths = glob.glob(os.path.join(root, "*", "*.tar.gz"))
for path in sorted(paths, key=lambda p: (os.path.getmtime(p), p)):
    if os.path.isfile(path):
        print(path)
PY
)
fi
[[ ${#ARCHIVE_BUNDLES[@]} -gt 0 ]] || die "no archived bundles found in $ARCHIVE_DIR/bundles${DEVICE:+/$DEVICE}"

STATE_DIR=$(dirname -- "$STATE_DB")
BACKUP_ROOT=${S2O_BACKUP_ROOT:-$STATE_DIR/backups}
BACKUP_DIR=""

if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "config: $CONFIG"
  echo "binary: $BIN"
  echo "vault: $VAULT_REPO"
  echo "state_db: $STATE_DB"
  echo "archive_dir: $ARCHIVE_DIR"
  echo "serve_root: $SERVE_ROOT"
  echo "work_dir: $WORK_DIR"
  echo "raw_sessions_dir: $RAW_REL"
  echo "project_notes: ${PROJECT_NOTES[*]:-}"
  echo "backup_root: $BACKUP_ROOT"
  echo "bundles (${#ARCHIVE_BUNDLES[@]}):"
  for b in "${ARCHIVE_BUNDLES[@]}"; do
    echo "  $(basename "$(dirname -- "$b")")/$(basename -- "$b")"
  done
  exit 0
fi

# Refuse to overwrite unrelated local vault edits, and make sure the local
# branch matches the remote before the script creates any commits.
git -C "$VAULT_REPO" rev-parse --is-inside-work-tree >/dev/null 2>&1 || die "vault is not a git repository: $VAULT_REPO"
dirty=$(git -C "$VAULT_REPO" status --porcelain)
if [[ -n "$dirty" ]]; then
  echo "s2o-rebuild: vault has uncommitted changes; clean it before rebuilding:" >&2
  echo "$dirty" >&2
  exit 1
fi
git -C "$VAULT_REPO" fetch "$GIT_REMOTE" "$GIT_BRANCH"
local_head=$(git -C "$VAULT_REPO" rev-parse HEAD)
remote_ref="$GIT_REMOTE/$GIT_BRANCH"
remote_head=$(git -C "$VAULT_REPO" rev-parse "$remote_ref")
if [[ "$local_head" != "$remote_head" ]]; then
  if git -C "$VAULT_REPO" merge-base --is-ancestor "$local_head" "$remote_head"; then
    git -C "$VAULT_REPO" merge --ff-only "$remote_ref"
  else
    die "vault local branch has diverged from $GIT_REMOTE/$GIT_BRANCH; resolve manually"
  fi
fi

if [[ "$DO_BACKUP" -eq 1 ]]; then
  mkdir -p -- "$BACKUP_ROOT"
  BACKUP_DIR="$BACKUP_ROOT/rebuild-$(date +%Y%m%d-%H%M%S)"
  mkdir -p -- "$BACKUP_DIR"
  if [[ -f "$STATE_DB" ]]; then
    cp -a -- "$STATE_DB" "$BACKUP_DIR/state.db"
  fi
  for suffix in -wal -shm; do
    if [[ -f "${STATE_DB}${suffix}" ]]; then
      cp -a -- "${STATE_DB}${suffix}" "$BACKUP_DIR/state.db${suffix}"
    fi
  done
  tar -C "$(dirname -- "$VAULT_REPO")" -czf "$BACKUP_DIR/vault.tar.gz" "$(basename -- "$VAULT_REPO")"
  cp -a -- "$CONFIG" "$BACKUP_DIR/config.yaml"
  git -C "$VAULT_REPO" rev-parse HEAD > "$BACKUP_DIR/vault-head.txt"
  echo "backup: $BACKUP_DIR"
else
  echo "backup: skipped"
fi

# Remember the titles assigned by earlier rebuilds. The fresh state DB reuses
# them during the first scan, avoiding repeated title-model calls and keeping
# readable raw filenames stable across test rebuilds.
if [[ -f "$STATE_DB" ]]; then
  python3 - "$STATE_DB" "$TITLE_SEED" <<'PY'
import json
import sqlite3
import sys

con = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
try:
    rows = con.execute(
        "select agent, source_id, title, project, started_at, source_path from sessions where title <> ''"
    ).fetchall()
finally:
    con.close()
with open(sys.argv[2], "w", encoding="utf-8") as fh:
    json.dump([
        {"agent": a, "source_id": sid, "title": t, "project": p or "", "started_at": st or "", "source_path": sp or ""}
        for a, sid, t, p, st, sp in rows
    ], fh, ensure_ascii=False)
print(f"preserved titles: {len(rows)}")
PY
fi

# Remove stale derived outputs. Existing project notes are removed too so a
# fresh state DB can render every configured project note without conflicts.
rm -rf -- "$VAULT_REPO/$RAW_REL"
for note in "${PROJECT_NOTES[@]}"; do
  rm -f -- "$VAULT_REPO/$note"
done

# GitSync only stages paths known to the fresh DB, so old raw-session and
# project-note deletions must be committed explicitly before the fresh rebuild.
CLEAR_PATHS=("$RAW_REL" "${PROJECT_NOTES[@]}")
CLEAR_PATHS_TO_STAGE=()
for path in "${CLEAR_PATHS[@]}"; do
  if [[ -e "$VAULT_REPO/$path" ]] || [[ -n "$(git -C "$VAULT_REPO" ls-files -- "$path")" ]]; then
    CLEAR_PATHS_TO_STAGE+=("$path")
  fi
done
if [[ ${#CLEAR_PATHS_TO_STAGE[@]} -gt 0 ]]; then
  git -C "$VAULT_REPO" add -A -- "${CLEAR_PATHS_TO_STAGE[@]}"
  if ! git -C "$VAULT_REPO" diff --cached --quiet -- "${CLEAR_PATHS_TO_STAGE[@]}"; then
    git -C "$VAULT_REPO" -c user.name="$GIT_USER_NAME" -c user.email="$GIT_USER_EMAIL" \
      commit -m "chore: clear derived notes for rebuild" -- "${CLEAR_PATHS_TO_STAGE[@]}"
    git -C "$VAULT_REPO" push "$GIT_REMOTE" "$GIT_BRANCH"
  fi
fi

# Fresh local state and materialized work directory.
rm -f -- "$STATE_DB" "${STATE_DB}-wal" "${STATE_DB}-shm"
mkdir -p -- "$WORK_DIR"
find "$WORK_DIR" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +

# Clear our own leftovers from an interrupted run and stage archived bundles in
# the inboxes expected by s2o-server ingest.
find "$SERVE_ROOT" -type f -path '*/inbox/rebuild-*.tar.gz' -delete
bundle_index=0
for bundle in "${ARCHIVE_BUNDLES[@]}"; do
  bundle_index=$((bundle_index + 1))
  bundle_device=$(basename "$(dirname -- "$bundle")")
  [[ "$bundle_device" != "bundles" ]] || die "invalid bundle path: $bundle"
  if [[ -n "$DEVICE" && "$bundle_device" != "$DEVICE" ]]; then
    die "bundle device $bundle_device does not match selected device $DEVICE"
  fi
  mkdir -p -- "$SERVE_ROOT/$bundle_device/inbox"
  # Ingest sorts inbox filenames; prefix with the chronological replay index so
  # the newest manifest (and its device display name) is applied last.
  staged_name=$(printf 'rebuild-%04d-%s' "$bundle_index" "$(basename -- "$bundle")")
  cp -f -- "$bundle" "$SERVE_ROOT/$bundle_device/inbox/$staged_name"
done

echo "ingesting ${#ARCHIVE_BUNDLES[@]} archived bundle(s)..."
ingest_args=(ingest --config "$CONFIG" --once)
if [[ -n "$DEVICE" ]]; then
  ingest_args+=(--device "$DEVICE")
fi
"$BIN" "${ingest_args[@]}"

# Seed the fresh state DB with preserved titles for sources present in the new
# archive. PrepareWithOptions reuses existing titles and therefore skips the
# title model for those sessions while allocating the same readable filenames.
if [[ -s "$TITLE_SEED" ]]; then
  python3 - "$STATE_DB" "$TITLE_SEED" <<'PY'
import datetime
import json
import sqlite3
import sys

with open(sys.argv[2], "r", encoding="utf-8") as fh:
    seeds = json.load(fh)
con = sqlite3.connect(sys.argv[1])
try:
    present = con.execute("select agent, relative_path from raw_files").fetchall()
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    seeded = 0
    for item in seeds:
        agent = item["agent"]
        source_id = item["source_id"]
        title = (item.get("title") or "").strip()
        if not title:
            continue
        matched = any(
            a == agent and (source_id in rel.replace("\\", "/") or rel.replace("\\", "/") in item.get("source_path", ""))
            for a, rel in present
        )
        if not matched:
            continue
        cur = con.execute(
            """insert or ignore into sessions(
                agent, source_id, source_path, source_kind, project, title,
                started_at, raw_path, status, source_hash, note_hash,
                baseline_at, approved_at, created_at, updated_at
            ) values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)""",
            (
                item["agent"], item["source_id"], "", "main",
                item.get("project") or "", title, item.get("started_at") or "",
                "", "pending_history", "", "", "", "", now, now,
            ),
        )
        seeded += cur.rowcount
    con.commit()
finally:
    con.close()
print(f"seeded preserved titles: {seeded}")
PY
fi

if [[ "$TAXONOMY_ENABLED" == "1" ]]; then
  echo "syncing taxonomy..."
  "$BIN" taxonomy sync --config "$CONFIG"
fi

echo "processing..."
"$BIN" process --config "$CONFIG" --once

# Do not publish empty project notes when processing failed to archive any
# session (for example because the title model is unavailable).
session_count=$(python3 - "$STATE_DB" <<'PY'
import sqlite3
import sys
con = sqlite3.connect(sys.argv[1])
try:
    print(con.execute("select count(*) from sessions").fetchone()[0])
finally:
    con.close()
PY
)
if [[ "$session_count" -eq 0 ]]; then
  echo "s2o-rebuild: processing produced no sessions; check process output and title-model availability (or pass --no-title-model)" >&2
  exit 1
fi

# Rebuild every configured project note from the fresh DB, including empty
# projects that have no sessions in this archive.
HELPER_DIR=$(mktemp -d "$REPO_ROOT/.s2o-rebuild-helper.XXXXXX")
cat > "$HELPER_DIR/main.go" <<'GOEOF'
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/app"
	"github.com/flyhigao/session2obesidian/internal/center"
	"github.com/flyhigao/session2obesidian/internal/ingest"
	"github.com/flyhigao/session2obesidian/internal/store"
)

func main() {
	if len(os.Args) != 2 {
		panic("usage: rebuild-project-notes <config>")
	}
	cfg, err := ingest.LoadConfig(os.Args[1])
	if err != nil {
		panic(err)
	}
	st, err := store.Open(cfg.StateDB)
	if err != nil {
		panic(err)
	}
	defer st.Close()

	devices, err := st.ListDevices()
	if err != nil {
		panic(err)
	}
	deviceID, deviceName := "rebuild", ""
	if len(devices) > 0 {
		deviceID = devices[0].DeviceID
		deviceName = devices[0].DeviceName
	}
	if deviceName == "" {
		deviceName = deviceID
	}
	appCfg, err := center.BuildAppConfigForDevice(cfg, deviceID, deviceName, nil)
	if err != nil {
		panic(err)
	}
	a, err := app.OpenWithStore(appCfg, cfg.StateDB, st)
	if err != nil {
		panic(err)
	}
	for _, project := range appCfg.Projects {
		rel, changed, err := a.RebuildProjectNote(project.Name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "project %s: %v\n", project.Name, err)
			os.Exit(1)
		}
		fmt.Printf("project-note %s changed=%v\n", rel, changed)
	}
	if _, err := a.Sync(context.Background(), "s2o-server rebuild project notes"); err != nil && !strings.Contains(err.Error(), "no managed notes to sync") {
		fmt.Fprintf(os.Stderr, "sync project notes: %v\n", err)
		os.Exit(1)
	}
}
GOEOF
go run "$HELPER_DIR/main.go" "$CONFIG"

# Verify the fresh DB and published vault are internally consistent.
python3 - "$STATE_DB" <<'PY'
import sqlite3
import sys

con = sqlite3.connect(sys.argv[1])
try:
    sessions = con.execute("select count(*) from sessions").fetchone()[0]
    not_archived = con.execute(
        "select count(*) from sessions where status not in ('archived','approved_history')"
    ).fetchone()[0]
    batches = con.execute("select count(*) from ingest_batches").fetchone()[0]
    processed = con.execute(
        "select count(*) from ingest_batches where status='processed'"
    ).fetchone()[0]
    failed_jobs = con.execute(
        "select count(*) from process_jobs where status='failed'"
    ).fetchone()[0]
    raw_files = con.execute("select count(*) from raw_files").fetchone()[0]
    managed = con.execute("select count(*) from managed_files").fetchone()[0]
finally:
    con.close()

assert sessions > 0, "fresh rebuild produced no sessions"
assert not_archived == 0, f"{not_archived} sessions are not archived"
assert batches > 0, "fresh rebuild produced no ingest batches"
assert processed == batches, f"only {processed}/{batches} batches were processed"
assert failed_jobs == 0, f"{failed_jobs} process jobs failed"
assert raw_files > 0, "fresh rebuild produced no raw files"
print(
    f"verified: sessions={sessions} batches={batches} "
    f"raw_files={raw_files} managed_files={managed}"
)
PY

raw_count=$(find "$VAULT_REPO/$RAW_REL" -type f -name '*.md' | wc -l)
[[ "$raw_count" -gt 0 ]] || die "no raw markdown notes were generated"

git_dirty=$(git -C "$VAULT_REPO" status --porcelain)
if [[ -n "$git_dirty" ]]; then
  echo "s2o-rebuild: vault still has uncommitted changes after rebuild:" >&2
  echo "$git_dirty" >&2
  exit 1
fi
head_after=$(git -C "$VAULT_REPO" rev-parse HEAD)
remote_after=$(git -C "$VAULT_REPO" rev-parse "$remote_ref")
[[ "$head_after" == "$remote_after" ]] || die "vault HEAD $head_after is not pushed to $remote_ref ($remote_after)"

if [[ "$DO_BACKUP" -eq 1 && "$KEEP_BACKUPS" -gt 0 ]]; then
  mapfile -t backups < <(find "$BACKUP_ROOT" -mindepth 1 -maxdepth 1 -type d -name 'rebuild-*' -printf '%T@ %p\n' | sort -nr | cut -d' ' -f2-)
  if (( ${#backups[@]} > KEEP_BACKUPS )); then
    for old in "${backups[@]:$KEEP_BACKUPS}"; do
      rm -rf -- "$old"
    done
  fi
fi

echo "rebuild complete: raw_notes=$raw_count"
git -C "$VAULT_REPO" log --oneline -3
