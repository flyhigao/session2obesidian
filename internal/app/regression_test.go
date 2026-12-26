package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type regressionEnv struct {
	tmp         string
	projectDir  string
	vault       string
	piRoot      string
	dshHome     string
	configPath  string
	rawDir      string
	projectNote string
}

func setupRegressionEnv(t *testing.T) *regressionEnv {
	t.Helper()
	tmp := t.TempDir()
	e := &regressionEnv{
		tmp:         tmp,
		projectDir:  filepath.Join(tmp, "project"),
		vault:       filepath.Join(tmp, "vault"),
		piRoot:      filepath.Join(tmp, "pi-sessions"),
		dshHome:     filepath.Join(tmp, "dsh"),
		configPath:  filepath.Join(tmp, "config", "config.yaml"),
		rawDir:      filepath.Join(tmp, "vault", "raw-sessions"),
		projectNote: filepath.Join(tmp, "vault", "02-Projects", "demo.md"),
	}
	if err := os.MkdirAll(e.projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.piRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(e.dshHome, 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *regressionEnv) initApp(t *testing.T) *App {
	t.Helper()
	_, err := Init(InitOptions{
		ConfigPath: e.configPath,
		DeviceName: "test-device",
		Timezone:   "UTC",
		VaultRepo:  e.vault,
		PiRoot:     e.piRoot,
		DshHome:    e.dshHome,
		AgentDump:  filepath.Join(e.tmp, "agent-dump"),
		Projects:   []config.Project{{Name: "demo", Path: e.projectDir}},
		Git:        config.GitConfig{Remote: "origin", Branch: "main", UserName: "Test User", UserEmail: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	a, err := Open(e.configPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return a
}

func TestHistoryApprovalSnapshotAnchorStability(t *testing.T) {
	e := setupRegressionEnv(t)
	oldCreated := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	writePiSession(t, e.piRoot, "2025-old-pi.jsonl", "pi-old", e.projectDir, oldCreated, []piMsg{
		{id: "a_b", role: "user", text: "Old question about Go", at: oldCreated.Add(time.Second)},
		{id: "a-b", role: "assistant", text: "Old answer about Go", at: oldCreated.Add(2 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 1 || res.PendingHistory != 0 {
		t.Fatalf("baseline scan res=%+v err=%v", res, err)
	}
	hp, err := a.HistoryPreview("pi-old")
	if err != nil {
		t.Fatalf("HistoryPreview: %v", err)
	}
	if len(hp.Messages) != 2 || hp.Messages[0].Anchor == "" || hp.Messages[1].Anchor == "" {
		t.Fatalf("missing preview anchors: %+v", hp.Messages)
	}
	if hp.Messages[0].Anchor == hp.Messages[1].Anchor {
		t.Fatalf("colliding normalized message IDs must get unique anchors: %q", hp.Messages[0].Anchor)
	}
	anchorFirst := hp.Messages[0].Anchor
	anchorSecond := hp.Messages[1].Anchor
	ap, err := a.HistoryApprove("pi-old")
	if err != nil {
		t.Fatalf("HistoryApprove: %v", err)
	}
	if ap.RawPath == "" {
		t.Fatalf("missing raw path: %+v", ap)
	}
	rawFull := filepath.Join(e.vault, filepath.FromSlash(ap.RawPath))
	note, err := os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "^"+anchorFirst) || !strings.Contains(string(note), "^"+anchorSecond) {
		t.Fatalf("managed note does not use assigned anchors:\n%s", note)
	}
	projectNote, err := os.ReadFile(e.projectNote)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(projectNote), "pi-old") {
		t.Fatalf("project note should list approved history session:\n%s", projectNote)
	}

	// A changed historical snapshot is auto-updated on scan: same note path is
	// rewritten, surviving anchor stays, and removed anchor is not reused.
	writePiSession(t, e.piRoot, "2025-old-pi.jsonl", "pi-old", e.projectDir, oldCreated, []piMsg{
		{id: "a_b", role: "user", text: "Old question about Go", at: oldCreated.Add(time.Second)},
		{id: "new-msg", role: "assistant", text: "Changed historical answer about SQLite", at: oldCreated.Add(3 * time.Second)},
	}, nil)
	scanRes, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan after history change: %v", err)
	}
	if scanRes.Updated != 1 || scanRes.PendingHistory != 0 || scanRes.Archived != 0 || scanRes.Conflicts != 0 {
		t.Fatalf("changed history should auto-update: %+v", scanRes)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-old")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != store.StatusArchived {
		t.Fatalf("status=%q want archived", sess.Status)
	}
	noteAfter, err := os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(noteAfter), "Changed historical answer about SQLite") {
		t.Fatalf("auto-updated note missing new content:\n%s", noteAfter)
	}
	if !strings.Contains(string(noteAfter), "^"+anchorFirst) {
		t.Fatalf("surviving message anchor changed on auto-update:\n%s", noteAfter)
	}
	if strings.Contains(string(noteAfter), "^"+anchorSecond) {
		t.Fatalf("removed message anchor should not be reused for new content:\n%s", noteAfter)
	}
	projectAfter, err := os.ReadFile(e.projectNote)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(projectAfter), "pi-old") {
		t.Fatalf("project note should still list auto-archived session:\n%s", projectAfter)
	}
	hp2, err := a.HistoryPreview("pi-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(hp2.Messages) != 2 || hp2.Messages[1].Anchor == anchorSecond {
		t.Fatalf("new message reused old removed anchor: %+v", hp2.Messages)
	}
}

func TestPreparedStartFallsBackToFirstMessage(t *testing.T) {
	msgTime := time.Date(2025, 5, 6, 7, 8, 9, 0, time.UTC)
	a := &App{Loc: time.UTC, Cfg: &config.Config{RawSessionsDir: "raw-sessions"}}
	ps := &PreparedSession{
		Ref:      model.SessionRef{Agent: "pi", SourceID: "pi-zero"},
		Messages: []PreparedMessage{{ID: "m1", Time: msgTime}},
	}
	if got := preparedStart(ps); !got.Equal(msgTime) {
		t.Fatalf("preparedStart=%s want %s", got, msgTime)
	}
	if got, want := a.rawPathFor(ps), "raw-sessions/2025-05-06/unknown/pi/unknown/untitled-pi-zero.md"; got != want {
		t.Fatalf("rawPathFor=%q want %q", got, want)
	}
	// Last-resort epoch fallback must be deterministic, never year 1.
	empty := &PreparedSession{Ref: model.SessionRef{Agent: "pi", SourceID: "pi-empty"}}
	if got, want := a.rawPathFor(empty), "raw-sessions/1970-01-01/unknown/pi/unknown/untitled-pi-empty.md"; got != want {
		t.Fatalf("empty rawPathFor=%q want %q", got, want)
	}
}

func TestTrustedSessionConflictPreviewAndRetry(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()
	created := time.Now().UTC().Add(5 * time.Second)
	writePiSession(t, e.piRoot, "new-pi.jsonl", "pi-new", e.projectDir, created, []piMsg{
		{id: "n1", role: "user", text: "New session note", at: created.Add(time.Second)},
	}, nil)
	expectedRaw := filepath.Join(e.vault, filepath.FromSlash(expectedRawRel("pi", "pi-new", e.projectDir, "", created)))
	mustWriteFile(t, expectedRaw, []byte("preexisting user file\n"))

	ro, err := OpenReadOnly(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := ro.Scan(true)
	ro.Close()
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if prev.Archived != 0 || prev.Conflicts != 1 {
		t.Fatalf("preview should report conflict: %+v", prev)
	}
	scan, err := a.Scan(false)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if scan.Archived != 0 || scan.Conflicts != 1 {
		t.Fatalf("scan should report conflict: %+v", scan)
	}
	got, _ := os.ReadFile(expectedRaw)
	if string(got) != "preexisting user file\n" {
		t.Fatalf("scan overwrote conflicting file: %q", got)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-new")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != store.StatusPendingHistory || sess.RawPath == "" {
		t.Fatalf("trusted session should be retained pending with raw path: %+v", sess)
	}
	if err := os.Remove(expectedRaw); err != nil {
		t.Fatal(err)
	}
	retry, err := a.Scan(false)
	if err != nil {
		t.Fatalf("retry scan: %v", err)
	}
	if retry.Archived != 1 || retry.Conflicts != 0 {
		t.Fatalf("retry should archive trusted session: %+v", retry)
	}
	sess, err = a.Store.GetSessionBySource("pi", "pi-new")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != store.StatusArchived {
		t.Fatalf("status=%q want archived", sess.Status)
	}
	if _, err := os.Stat(expectedRaw); err != nil {
		t.Fatalf("retried note missing: %v", err)
	}
}

// Regression: HistoryPreview/HistoryApprove rebuild refs from the state DB,
// which lacks DSH-only export metadata. With a working agent-dump binary the
// missing relative path/format/compression fields used to abort validation.
func TestHistoryDSHRefEnrichmentWithAgentDump(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	writeDSHSession(t, e.dshHome, "dsh-old", e.projectDir, created, []dshEvent{
		{id: "du1", role: "user", text: "DSH question about SQLite", at: created.Add(time.Second)},
		{id: "da1", role: "assistant", text: "DSH answer about SQLite", at: created.Add(2 * time.Second)},
	})

	fake := filepath.Join(e.tmp, "agent-dump")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo "agent-dump fake 1.0"; exit 0; fi
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--output" ]; then shift; out="$1"; fi
  shift
done
[ -n "$out" ] || exit 2
found=$(find "$DSH_HOME/sessions" -type f -name 'session.v4.jsonl' -print -quit)
[ -n "$found" ] || { echo "missing transformed DSH session" >&2; exit 3; }
cat > "$out/export.json" <<'JSON'
{"id":"dsh-old","messages":[{"id":"du1","role":"user","parts":[{"type":"text","text":"DSH question about SQLite"}]},{"id":"da1","role":"assistant","parts":[{"type":"text","text":"DSH answer about SQLite"}]}]}
JSON
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 1 || res.PendingHistory != 0 {
		t.Fatalf("scan res=%+v err=%v", res, err)
	}
	hp, err := a.HistoryPreview("dsh-old")
	if err != nil {
		t.Fatalf("HistoryPreview with agent-dump: %v", err)
	}
	if len(hp.Messages) != 2 {
		t.Fatalf("preview messages=%d want 2", len(hp.Messages))
	}
	ap, err := a.HistoryApprove("dsh-old")
	if err != nil {
		t.Fatalf("HistoryApprove with agent-dump: %v", err)
	}
	if ap.RawPath == "" {
		t.Fatalf("missing raw path: %+v", ap)
	}
	prev, err := a.Scan(true)
	if err != nil {
		t.Fatalf("post-approval preview: %v", err)
	}
	if prev.PendingHistory != 0 || prev.Unchanged != 1 {
		t.Fatalf("manually approved session should stay unchanged on rescan: %+v", prev)
	}
}

func TestDuplicateLatestWinsBlacklistAndEmptyDeferred(t *testing.T) {
	e := setupRegressionEnv(t)
	backupRoot := filepath.Join(e.tmp, "dsh-backup")
	if err := os.MkdirAll(backupRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	created := time.Now().UTC().Add(10 * time.Second)
	events := []dshEvent{{id: "m1", role: "user", text: "hello duplicate", at: created}}
	primaryPath := writeDSHSession(t, e.dshHome, "dup-dsh", e.projectDir, created, events)
	backupPath := writeDSHSession(t, backupRoot, "dup-dsh", e.projectDir, created, events)
	oldTime := time.Now().Add(-2 * time.Hour)
	newTime := time.Now().Add(-1 * time.Hour)
	if err := os.Chtimes(primaryPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(backupPath, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	emptyCreated := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	writePiSession(t, e.piRoot, "2025-empty-pi.jsonl", "pi-empty", e.projectDir, emptyCreated, nil, nil)

	res, err := Init(InitOptions{
		ConfigPath: e.configPath,
		DeviceName: "test-device",
		Timezone:   "UTC",
		VaultRepo:  e.vault,
		PiRoot:     e.piRoot,
		DshHome:    e.dshHome,
		DshHomes:   []string{backupRoot},
		AgentDump:  filepath.Join(e.tmp, "agent-dump"),
		Projects:   []config.Project{{Name: "demo", Path: e.projectDir}},
		Git:        config.GitConfig{Remote: "origin", Branch: "main", UserName: "Test User", UserEmail: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.DuplicatesResolved != 1 || res.Blacklisted != 1 || res.SkippedEmpty != 1 || res.PendingHistory != 1 || res.BaselineMain != 1 {
		t.Fatalf("Init result=%+v", res)
	}
	a, err := Open(e.configPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer a.Close()

	sess, err := a.Store.GetSessionBySource("dsh", "dup-dsh")
	if err != nil {
		t.Fatalf("winner not inserted: %v", err)
	}
	if sess.SourcePath != backupPath {
		t.Fatalf("winner SourcePath=%q want latest backup %q", sess.SourcePath, backupPath)
	}
	blacklisted, err := a.Store.ListBlacklistedPaths()
	if err != nil {
		t.Fatal(err)
	}
	if !blacklisted[filepath.Clean(filepath.Dir(primaryPath))] {
		t.Fatalf("older duplicate dir not blacklisted: %+v", blacklisted)
	}
	if blacklisted[filepath.Clean(filepath.Dir(backupPath))] {
		t.Fatalf("latest duplicate dir must not be blacklisted: %+v", blacklisted)
	}
	if empty, _ := a.Store.GetSessionBySource("pi", "pi-empty"); empty != nil {
		t.Fatalf("empty session should be skipped during init: %+v", empty)
	}

	scan, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.Blacklisted != 1 || scan.DuplicatesResolved != 0 || scan.SkippedEmpty != 1 || scan.Archived != 1 || scan.PendingHistory != 0 {
		t.Fatalf("second scan should skip blacklisted copy and empty session, auto-archive historical winner: %+v", scan)
	}
	if empty, _ := a.Store.GetSessionBySource("pi", "pi-empty"); empty != nil {
		t.Fatalf("empty session should still be skipped during scan: %+v", empty)
	}

	// Once the previously empty session gets content it is added as history.
	writePiSession(t, e.piRoot, "2025-empty-pi.jsonl", "pi-empty", e.projectDir, emptyCreated, []piMsg{
		{id: "u1", role: "user", text: "content arrived later", at: emptyCreated.Add(time.Minute)},
	}, nil)
	scan, err = a.Scan(false)
	if err != nil {
		t.Fatalf("Scan after content: %v", err)
	}
	if scan.SkippedEmpty != 0 || scan.Blacklisted != 1 || scan.DuplicatesResolved != 0 || scan.Archived != 1 || scan.PendingHistory != 0 {
		t.Fatalf("scan after content=%+v", scan)
	}
	sess, err = a.Store.GetSessionBySource("pi", "pi-empty")
	if err != nil {
		t.Fatalf("non-empty session not inserted: %v", err)
	}
	msgs, err := a.Store.ListMessages(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].RedactedText, "content arrived later") {
		t.Fatalf("messages=%+v", msgs)
	}
}

func TestScanSkipsEmptyNewSessionUntilContent(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()

	created := time.Now().UTC().Add(5 * time.Second)
	writePiSession(t, e.piRoot, "new-empty-pi.jsonl", "pi-new-empty", e.projectDir, created, nil, nil)
	scan, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.SkippedEmpty != 1 || scan.Archived != 0 {
		t.Fatalf("scan empty=%+v", scan)
	}
	if sess, _ := a.Store.GetSessionBySource("pi", "pi-new-empty"); sess != nil {
		t.Fatalf("empty new session inserted: %+v", sess)
	}

	writePiSession(t, e.piRoot, "new-empty-pi.jsonl", "pi-new-empty", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "now it has a message", at: created.Add(time.Second)},
	}, nil)
	scan, err = a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.SkippedEmpty != 0 || scan.Archived != 1 {
		t.Fatalf("scan content=%+v", scan)
	}
	if sess, err := a.Store.GetSessionBySource("pi", "pi-new-empty"); err != nil || sess.Status != store.StatusArchived {
		t.Fatalf("session=%+v err=%v", sess, err)
	}
}

func TestScanCollidingShortIDsGetDistinctPaths(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()

	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	id1 := "01a11a20-c465-73d1-9511-5b3c380ef38f"
	id2 := "01a11a20-f1d6-7753-9ae3-a614b7fa0da9"
	msgs := []piMsg{{id: "u1", role: "user", text: "same title for both sessions", at: created.Add(time.Second)}}
	writePiSession(t, e.piRoot, "collision-a.jsonl", id1, e.projectDir, created, msgs, nil)
	writePiSession(t, e.piRoot, "collision-b.jsonl", id2, e.projectDir, created, msgs, nil)

	scan, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.Conflicts != 0 || scan.Archived != 2 || len(scan.Issues) != 0 {
		t.Fatalf("scan collision=%+v", scan)
	}
	s1, err := a.Store.GetSessionBySource("pi", id1)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := a.Store.GetSessionBySource("pi", id2)
	if err != nil {
		t.Fatal(err)
	}
	if s1.RawPath == s2.RawPath {
		t.Fatalf("colliding sessions shared raw path %q", s1.RawPath)
	}
	if !strings.HasSuffix(s1.RawPath, "-01a11a20.md") {
		t.Fatalf("first session path=%q", s1.RawPath)
	}
	if !strings.HasSuffix(s2.RawPath, "-01a11a20-f1d.md") {
		t.Fatalf("second session path=%q", s2.RawPath)
	}
	for _, sess := range []*store.Session{s1, s2} {
		full := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
		data, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", full, err)
		}
		if !strings.Contains(string(data), sess.SourceID) {
			t.Fatalf("note %s does not contain source id %s", sess.RawPath, sess.SourceID)
		}
	}
}
