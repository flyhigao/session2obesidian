package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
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
		{id: "u2", role: "user", text: "Second old question", at: oldCreated.Add(3 * time.Second)},
		{id: "u3", role: "user", text: "Third old question", at: oldCreated.Add(4 * time.Second)},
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
	if len(hp.Messages) != 4 || hp.Messages[0].Anchor == "" || hp.Messages[1].Anchor == "" {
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
		{id: "u2", role: "user", text: "Second old question", at: oldCreated.Add(4 * time.Second)},
		{id: "u3", role: "user", text: "Third old question", at: oldCreated.Add(5 * time.Second)},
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
	if len(hp2.Messages) != 4 || hp2.Messages[1].Anchor == anchorSecond {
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
	if got, want := a.rawPathFor(ps), "raw-sessions/unknown/unknown/untitled-202505-pi-pi-zero.md"; got != want {
		t.Fatalf("rawPathFor=%q want %q", got, want)
	}
	// Last-resort epoch fallback must be deterministic, never year 1.
	empty := &PreparedSession{Ref: model.SessionRef{Agent: "pi", SourceID: "pi-empty"}}
	if got, want := a.rawPathFor(empty), "raw-sessions/unknown/unknown/untitled-197001-pi-pi-empty.md"; got != want {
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
		{id: "n2", role: "user", text: "Second note", at: created.Add(2 * time.Second)},
		{id: "n3", role: "user", text: "Third note", at: created.Add(3 * time.Second)},
	}, nil)
	expectedRaw := filepath.Join(e.vault, filepath.FromSlash(expectedRawRel("pi", "pi-new", e.projectDir, "New session note", created)))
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
		{id: "du2", role: "user", text: "Second DSH question", at: created.Add(3 * time.Second)},
		{id: "du3", role: "user", text: "Third DSH question", at: created.Add(4 * time.Second)},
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
{"id":"dsh-old","messages":[{"id":"du1","role":"user","parts":[{"type":"text","text":"DSH question about SQLite"}]},{"id":"da1","role":"assistant","parts":[{"type":"text","text":"DSH answer about SQLite"}]},{"id":"du2","role":"user","parts":[{"type":"text","text":"Second DSH question"}]},{"id":"du3","role":"user","parts":[{"type":"text","text":"Third DSH question"}]}]}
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
	if len(hp.Messages) != 4 {
		t.Fatalf("preview messages=%d want 4", len(hp.Messages))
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
	events := []dshEvent{
		{id: "m1", role: "user", text: "hello duplicate", at: created},
		{id: "m2", role: "user", text: "second duplicate", at: created.Add(time.Second)},
		{id: "m3", role: "user", text: "third duplicate", at: created.Add(2 * time.Second)},
	}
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
		{id: "u2", role: "user", text: "second user message", at: emptyCreated.Add(2 * time.Minute)},
		{id: "u3", role: "user", text: "third user message", at: emptyCreated.Add(3 * time.Minute)},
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
	if len(msgs) != 3 || !strings.Contains(msgs[0].RedactedText, "content arrived later") {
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

	// One or two user messages are still below the ingestion threshold.
	writePiSession(t, e.piRoot, "new-empty-pi.jsonl", "pi-new-empty", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "now it has a message", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "but only two user messages", at: created.Add(2 * time.Second)},
	}, nil)
	scan, err = a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.SkippedEmpty != 0 || scan.SkippedFewUserMsgs != 1 || scan.Archived != 0 {
		t.Fatalf("scan two-user=%+v", scan)
	}
	if sess, _ := a.Store.GetSessionBySource("pi", "pi-new-empty"); sess != nil {
		t.Fatalf("session below user-message threshold inserted: %+v", sess)
	}

	writePiSession(t, e.piRoot, "new-empty-pi.jsonl", "pi-new-empty", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "now it has a message", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "second message", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "third message", at: created.Add(3 * time.Second)},
	}, nil)
	scan, err = a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.SkippedEmpty != 0 || scan.SkippedFewUserMsgs != 0 || scan.Archived != 1 {
		t.Fatalf("scan content=%+v", scan)
	}
	if sess, err := a.Store.GetSessionBySource("pi", "pi-new-empty"); err != nil || sess.Status != store.StatusArchived {
		t.Fatalf("session=%+v err=%v", sess, err)
	}
}

func TestTitleChangeKeepsRawPathAndInternalLinksStable(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()

	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	write := func(title string) {
		writeDSHSessionWithTitle(t, e.dshHome, "dsh-title", e.projectDir, created, title, []dshEvent{
			{id: "u1", role: "user", text: "Go question one", at: created.Add(time.Second)},
			{id: "u2", role: "user", text: "Go question two", at: created.Add(2 * time.Second)},
			{id: "u3", role: "user", text: "Go question three", at: created.Add(3 * time.Second)},
		})
	}

	write("Old Title")
	scan, err := a.Scan(false)
	if err != nil || scan.Archived != 1 || scan.Conflicts != 0 {
		t.Fatalf("first scan=%+v err=%v", scan, err)
	}
	sess, err := a.Store.GetSessionBySource("dsh", "dsh-title")
	if err != nil {
		t.Fatal(err)
	}
	oldRel := sess.RawPath
	wantOld := expectedRawRel("dsh", "dsh-title", e.projectDir, "Old Title", created)
	if oldRel != wantOld || !strings.HasPrefix(oldRel, "raw-sessions/test-device/") || !strings.Contains(oldRel, "/old-title-202601-dsh-") {
		t.Fatalf("unexpected raw path: got=%q want=%q", oldRel, wantOld)
	}
	oldFull := filepath.Join(e.vault, filepath.FromSlash(oldRel))
	note, err := os.ReadFile(oldFull)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "# Old Title") || !strings.Contains(string(note), strings.TrimSuffix(oldRel, ".md")+"#^") {
		t.Fatalf("old note missing title or internal anchor link:\n%s", note)
	}

	write("New Title")
	scan, err = a.Scan(false)
	if err != nil || scan.Updated != 1 || scan.Archived != 0 || scan.Conflicts != 0 {
		t.Fatalf("title-change scan=%+v err=%v", scan, err)
	}
	sess, err = a.Store.GetSessionBySource("dsh", "dsh-title")
	if err != nil {
		t.Fatal(err)
	}
	if sess.RawPath != oldRel {
		t.Fatalf("title change moved raw path: old=%q new=%q", oldRel, sess.RawPath)
	}
	if sess.Title != "New Title" {
		t.Fatalf("stored title=%q want New Title", sess.Title)
	}
	note, err = os.ReadFile(oldFull)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "# New Title") {
		t.Fatalf("renamed title not updated in note:\n%s", note)
	}
	if !strings.Contains(string(note), strings.TrimSuffix(oldRel, ".md")+"#^") {
		t.Fatalf("internal anchor link should still use stable raw path %q:\n%s", oldRel, note)
	}
	newRel := strings.Replace(oldRel, "old-title-", "new-title-", 1)
	if _, err := os.Stat(filepath.Join(e.vault, filepath.FromSlash(newRel))); !os.IsNotExist(err) {
		t.Fatalf("title change should not create a second file at %q (err=%v)", newRel, err)
	}
}

func TestPiTitleFallbackUsesFirstUserFiveLines(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()

	created := time.Now().UTC().Add(5 * time.Second)
	writePiSession(t, e.piRoot, "title-fallback.jsonl", "pi-title-fallback", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "  第一行  标题\n\n第二行 ghp_abcdefghijklmnopqrstuvwxyz1234567890\n第三行\n第四行\n第五行\n第六行不应进入标题", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "第二问", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "第三问", at: created.Add(3 * time.Second)},
	}, nil)

	res, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Archived != 1 || res.Conflicts != 0 {
		t.Fatalf("unexpected scan result: %+v", res)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-title-fallback")
	if err != nil {
		t.Fatal(err)
	}
	wantTitle := "第一行 标题 第二行 [REDACTED:GITHUB_TOKEN] 第三行 第四行 第五行"
	if sess.Title != wantTitle {
		t.Fatalf("title=%q want %q", sess.Title, wantTitle)
	}
	if strings.Contains(sess.Title, "第六行") || strings.Contains(sess.Title, "ghp_") {
		t.Fatalf("title contains line beyond fifth or raw secret: %q", sess.Title)
	}
	if strings.Contains(sess.RawPath, "untitled-") {
		t.Fatalf("raw path should use derived title, got %q", sess.RawPath)
	}
	note, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(sess.RawPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "# "+wantTitle+"\n") {
		t.Fatalf("note heading missing derived title:\n%s", note)
	}
	if strings.Contains(string(note), "ghp_abcdefghijklmnopqrstuvwxyz1234567890") {
		t.Fatalf("note leaked raw secret:\n%s", note)
	}
}

func TestInitSkipsSessionsBelowUserMessageThreshold(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	writePiSession(t, e.piRoot, "too-few.jsonl", "pi-two-users", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "first", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "second", at: created.Add(2 * time.Second)},
		{id: "a1", role: "assistant", text: "answer", at: created.Add(3 * time.Second)},
	}, nil)
	writePiSession(t, e.piRoot, "enough.jsonl", "pi-three-users", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "first", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "second", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "third", at: created.Add(3 * time.Second)},
	}, nil)
	res, err := Init(InitOptions{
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
	if res.PendingHistory != 1 || res.SkippedFewUserMsgs != 1 || res.BaselineMain != 2 {
		t.Fatalf("unexpected Init result: %+v", res)
	}
	a, err := Open(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if sess, _ := a.Store.GetSessionBySource("pi", "pi-two-users"); sess != nil {
		t.Fatalf("init inserted session below threshold: %+v", sess)
	}
	if sess, err := a.Store.GetSessionBySource("pi", "pi-three-users"); err != nil || sess.Status != store.StatusPendingHistory {
		t.Fatalf("init should insert 3-user session: sess=%+v err=%v", sess, err)
	}
}

func TestScanCollidingShortIDsGetDistinctPaths(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()

	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	id1 := "01a11a20-c465-73d1-9511-5b3c380ef38f"
	id2 := "01a11a20-f1d6-7753-9ae3-a614b7fa0da9"
	msgs := []piMsg{
		{id: "u1", role: "user", text: "same title for both sessions", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "same title second message", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "same title third message", at: created.Add(3 * time.Second)},
	}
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
	if !strings.HasSuffix(s1.RawPath, "-202601-pi-01a11a20.md") {
		t.Fatalf("first session path=%q", s1.RawPath)
	}
	if !strings.HasSuffix(s2.RawPath, "-202601-pi-01a11a20-f1d.md") {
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

func TestScanGeneratesTitleWithModelFromFullConversation(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	a.Close()

	type chatMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	var (
		mu          sync.Mutex
		calls       int
		authHeader  string
		modelName   string
		chatRequest []chatMessage
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var payload struct {
			Model    string        `json:"model"`
			Messages []chatMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls++
		authHeader = r.Header.Get("Authorization")
		modelName = payload.Model
		chatRequest = payload.Messages
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"标题：模型生成标题。\n补充解释"}}]}`)
	}))
	defer srv.Close()

	cfg, err := config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TitleModel = config.TitleModelConfig{
		BaseURL:        srv.URL + "/v1",
		Model:          "test-title-model",
		APIKey:         "test-title-key",
		TimeoutSeconds: 5,
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sessionID := "01b3b3b3-0000-7000-8000-000000000001"
	var msgs []piMsg
	for i := 1; i <= 25; i++ {
		text := fmt.Sprintf("user message %d", i)
		if i == 1 {
			text = "use key sk-aaaaaaaaaaaaaaaaaaaaaaaa please fix the title"
		}
		msgs = append(msgs,
			piMsg{id: fmt.Sprintf("u%d", i), role: "user", text: text, at: created.Add(time.Duration(2*i) * time.Second)},
			piMsg{id: fmt.Sprintf("a%d", i), role: "assistant", text: "assistant reply should not be sent", at: created.Add(time.Duration(2*i+1) * time.Second)},
		)
	}
	writePiSession(t, e.piRoot, "model-title.jsonl", sessionID, e.projectDir, created, msgs, nil)

	reopened, err := Open(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	preview, err := reopened.Scan(true)
	if err != nil {
		t.Fatalf("preview scan: %v", err)
	}
	if len(preview.Issues) != 0 {
		t.Fatalf("preview issues: %+v", preview.Issues)
	}
	mu.Lock()
	if calls != 0 {
		t.Fatalf("preview must not call title model, calls=%d", calls)
	}
	mu.Unlock()

	scan, err := reopened.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.Archived != 1 || len(scan.Issues) != 0 {
		t.Fatalf("scan result=%+v", scan)
	}
	mu.Lock()
	if calls != 1 || authHeader != "Bearer test-title-key" || modelName != "test-title-model" {
		t.Fatalf("model request calls=%d auth=%q model=%q", calls, authHeader, modelName)
	}
	var sentUser string
	for _, m := range chatRequest {
		if m.Role == "user" {
			sentUser = m.Content
		}
	}
	mu.Unlock()
	if !strings.Contains(sentUser, "[REDACTED:API_KEY]") || strings.Contains(sentUser, "sk-aaaaaaaaaaaaaaaaaaaaaaaa") {
		t.Fatalf("title request was not redacted: %q", sentUser)
	}
	for i := 2; i <= 10; i++ {
		if !strings.Contains(sentUser, fmt.Sprintf("user message %d\n", i)) {
			t.Fatalf("title request missing leading user message %d: %q", i, sentUser)
		}
	}
	for i := 16; i <= 25; i++ {
		if !strings.Contains(sentUser, fmt.Sprintf("user message %d\n", i)) {
			t.Fatalf("title request missing trailing user message %d: %q", i, sentUser)
		}
	}
	for i := 11; i <= 15; i++ {
		if strings.Contains(sentUser, fmt.Sprintf("user message %d", i)) {
			t.Fatalf("title request should omit middle user message %d: %q", i, sentUser)
		}
	}
	if strings.Contains(sentUser, "assistant reply should not be sent") {
		t.Fatalf("title request must not include assistant messages: %q", sentUser)
	}
	if strings.Count(sentUser, "user message 10\n") != 1 {
		t.Fatalf("title request duplicated a user message: %q", sentUser)
	}

	sess, err := reopened.Store.GetSessionBySource("pi", sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Title != "模型生成标题" {
		t.Fatalf("stored title=%q", sess.Title)
	}
	if wantSuffix := render.TitleSlug(sess.Title) + "-202601-pi-" + sessionID[:8] + ".md"; !strings.HasSuffix(sess.RawPath, wantSuffix) {
		t.Fatalf("raw path=%q want suffix %q", sess.RawPath, wantSuffix)
	}
	noteBytes, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(sess.RawPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(noteBytes), "# 模型生成标题") {
		t.Fatalf("note missing generated heading:\n%s", noteBytes)
	}

	second, err := reopened.Scan(false)
	if err != nil {
		t.Fatalf("second Scan: %v", err)
	}
	if second.Archived != 0 || second.Updated != 0 || len(second.Issues) != 0 {
		t.Fatalf("second scan should be stable: %+v", second)
	}
	mu.Lock()
	if calls != 1 {
		t.Fatalf("existing title must be reused without another model call, calls=%d", calls)
	}
	mu.Unlock()
}
