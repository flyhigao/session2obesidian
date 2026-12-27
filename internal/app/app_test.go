package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/source"
)

func expectedRawRel(agent, sourceID, cwd, title string, created time.Time) string {
	return render.RawNoteRelPath(model.SessionRef{
		Agent: agent, SourceID: sourceID, Cwd: cwd, Title: title, CreatedAt: created,
	}, "test-device", time.UTC, created, "raw-sessions")
}

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeJSONL(t *testing.T, path string, records []any) {
	t.Helper()
	var sb strings.Builder
	for _, r := range records {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(b)
		sb.WriteByte('\n')
	}
	mustWriteFile(t, path, []byte(sb.String()))
}

type piMsg struct {
	id, role, text string
	at             time.Time
}

func writePiSession(t *testing.T, root, filename, id, cwd string, created time.Time, msgs []piMsg, extraHeader map[string]any) string {
	t.Helper()
	header := map[string]any{
		"type":      "session",
		"version":   3,
		"id":        id,
		"timestamp": created.UTC().Format(time.RFC3339),
		"cwd":       cwd,
	}
	for k, v := range extraHeader {
		header[k] = v
	}
	records := []any{header}
	prev := ""
	for _, m := range msgs {
		entryID := m.id
		var parent any
		if prev != "" {
			parent = prev
		}
		records = append(records, map[string]any{
			"type":     "message",
			"id":       entryID,
			"parentId": parent,
			"message": map[string]any{
				"role":      m.role,
				"content":   m.text,
				"timestamp": m.at.UTC().Format(time.RFC3339),
			},
		})
		prev = entryID
	}
	path := filepath.Join(root, filename)
	writeJSONL(t, path, records)
	return path
}

type dshEvent struct {
	id, role, text string
	at             time.Time
}

func writeDSHSession(t *testing.T, dshHome, id, cwd string, created time.Time, events []dshEvent) string {
	t.Helper()
	return writeDSHSessionWithTitle(t, dshHome, id, cwd, created, "", events)
}

func writeDSHSessionWithTitle(t *testing.T, dshHome, id, cwd string, created time.Time, title string, events []dshEvent) string {
	t.Helper()
	records := []any{map[string]any{
		"type":            "session",
		"id":              id,
		"cwd":             cwd,
		"createdAt":       created.UTC().Format(time.RFC3339),
		"version":         4,
		"delegationDepth": 0,
	}}
	seqOffset := 0
	if title != "" {
		records = append(records, map[string]any{
			"type": "session/title",
			"seq":  1,
			"time": created.UTC().Format(time.RFC3339),
			"data": map[string]any{"title": title},
		})
		seqOffset = 1
	}
	for i, e := range events {
		seq := i + 1 + seqOffset
		if e.role == "user" {
			records = append(records, map[string]any{
				"seq":       seq,
				"type":      "user/message",
				"time":      e.at.UTC().Format(time.RFC3339),
				"surfaceOp": "append",
				"data": map[string]any{
					"id":      e.id,
					"source":  map[string]any{"kind": "user"},
					"content": e.text,
				},
			})
		} else {
			records = append(records, map[string]any{
				"seq":       seq,
				"type":      "assistant/message",
				"time":      e.at.UTC().Format(time.RFC3339),
				"surfaceOp": "append",
				"data": map[string]any{
					"id": e.id,
					"message": map[string]any{
						"id":      e.id,
						"content": []any{map[string]any{"type": "text", "text": e.text}},
					},
				},
			})
		}
	}
	dir := filepath.Join(dshHome, "sessions", source.DSHProjectSlug(cwd), source.DSHSessionDirName(id))
	path := filepath.Join(dir, "session.v4.jsonl")
	writeJSONL(t, path, records)
	return path
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupRepo(t *testing.T, tmp, vault, remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	if err := os.MkdirAll(vault, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(remote, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, remote, "init", "--bare")
	runGit(t, vault, "init", "-b", "main")
	runGit(t, vault, "config", "user.name", "Test User")
	runGit(t, vault, "config", "user.email", "test@example.com")
	runGit(t, vault, "commit", "--allow-empty", "-m", "initial")
	runGit(t, vault, "remote", "add", "origin", remote)
	runGit(t, vault, "push", "-u", "origin", "main")
}

func TestP0EndToEnd(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "project")
	vault := filepath.Join(tmp, "vault")
	piRoot := filepath.Join(tmp, "pi-sessions")
	dshHome := filepath.Join(tmp, "dsh")
	configPath := filepath.Join(tmp, "config", "config.yaml")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldCreated := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	// Pi baseline session containing a secret token and a knowledge keyword.
	writePiSession(t, piRoot, "2025-old-pi.jsonl", "pi-old", projectDir, oldCreated, []piMsg{
		{id: "m1", role: "user", text: "Please help with Go and this token ghp_abcdefghijklmnopqrstuvwxyz1234567890", at: oldCreated.Add(time.Second)},
		{id: "m2", role: "assistant", text: "Here is a Go answer with secret password=supersecretvalue123", at: oldCreated.Add(2 * time.Second)},
		{id: "m3", role: "user", text: "Second question about Go", at: oldCreated.Add(3 * time.Second)},
		{id: "m4", role: "user", text: "Third question about Go", at: oldCreated.Add(4 * time.Second)},
	}, nil)
	// Non-main baseline session must be skipped and never archived.
	writePiSession(t, piRoot, "2025-review-pi.jsonl", "pi-review", projectDir, oldCreated, []piMsg{
		{id: "r1", role: "user", text: "review me", at: oldCreated},
	}, map[string]any{"origin": "review"})

	// DSH historical session.
	writeDSHSession(t, dshHome, "dsh-old", projectDir, oldCreated, []dshEvent{
		{id: "du1", role: "user", text: "DSH question about SQLite", at: oldCreated.Add(time.Second)},
		{id: "da1", role: "assistant", text: "DSH answer about SQLite with api_key=anotherhiddenvalue123", at: oldCreated.Add(2 * time.Second)},
		{id: "du2", role: "user", text: "Second DSH question about SQLite", at: oldCreated.Add(3 * time.Second)},
		{id: "du3", role: "user", text: "Third DSH question about SQLite", at: oldCreated.Add(4 * time.Second)},
	})

	initRes, err := Init(InitOptions{
		ConfigPath: configPath,
		DeviceName: "test-device",
		Timezone:   "UTC",
		VaultRepo:  vault,
		PiRoot:     piRoot,
		DshHome:    dshHome,
		AgentDump:  filepath.Join(tmp, "agent-dump"),
		Projects:   []config.Project{{Name: "demo", Path: projectDir}},
		Git:        config.GitConfig{Remote: "origin", Branch: "main", UserName: "Test User", UserEmail: "test@example.com"},
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if initRes.BaselineMain != 2 || initRes.PendingHistory != 2 {
		t.Fatalf("unexpected init result: %+v", initRes)
	}
	if initRes.Kinds["review"] != 1 {
		t.Fatalf("expected one skipped review session, kinds=%v", initRes.Kinds)
	}
	entries, _ := os.ReadDir(vault)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			t.Fatalf("init must not write notes, found %s", e.Name())
		}
	}

	// Read-only scan preview: non-empty historical sessions would be auto-archived.
	ro, err := OpenReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := ro.Scan(true)
	if err != nil {
		t.Fatal(err)
	}
	if prev.PendingHistory != 0 || prev.Archived != 2 {
		t.Fatalf("unexpected baseline preview: %+v", prev)
	}
	ro.Close()

	// Actual baseline scan auto-archives non-empty historical sessions.
	a, err := Open(configPath)
	if err != nil {
		t.Fatal(err)
	}
	scanRes, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scanRes.PendingHistory != 0 || scanRes.Archived != 2 || scanRes.Conflicts != 0 {
		t.Fatalf("unexpected baseline scan: %+v", scanRes)
	}
	if scanRes.SkippedKinds["review"] != 1 {
		t.Fatalf("expected skipped review, got %+v", scanRes.SkippedKinds)
	}
	// History preview is redacted and read-only.
	hp, err := a.HistoryPreview("pi-old")
	if err != nil {
		t.Fatalf("HistoryPreview: %v", err)
	}
	if strings.Contains(hp.Messages[0].Text, "ghp_abcdefghijklmnopqrstuvwxyz1234567890") {
		t.Fatalf("preview leaked raw token: %q", hp.Messages[0].Text)
	}
	if !strings.Contains(hp.Messages[0].Text, "[REDACTED:GITHUB_TOKEN]") {
		t.Fatalf("preview missing redaction placeholder: %q", hp.Messages[0].Text)
	}
	if len(hp.Messages) != 4 || hp.SnapshotHash == "" {
		t.Fatalf("unexpected preview: %+v", hp)
	}
	// Historical session note is auto-written by scan.
	rawPi := filepath.Join(vault, filepath.FromSlash(expectedRawRel("pi", "pi-old", projectDir, "Please help with Go and this token [REDACTED:GITHUB_TOKEN]", oldCreated)))
	if _, err := os.Stat(rawPi); err != nil {
		t.Fatalf("history note should be auto-written: %v", err)
	}
	// Manual approve remains supported and binds the current snapshot.
	ap, err := a.HistoryApprove("pi-old")
	if err != nil {
		t.Fatalf("HistoryApprove: %v", err)
	}
	if ap.SnapshotHash != hp.SnapshotHash || ap.RawPath == "" {
		t.Fatalf("unexpected approve result: %+v", ap)
	}
	noteBytes, err := os.ReadFile(filepath.Join(vault, filepath.FromSlash(ap.RawPath)))
	if err != nil {
		t.Fatalf("approved note missing: %v", err)
	}
	note := string(noteBytes)
	if strings.Contains(note, "ghp_abcdefghijklmnopqrstuvwxyz1234567890") || strings.Contains(note, "supersecretvalue123") {
		t.Fatalf("raw note leaked secret:\n%s", note)
	}
	if !strings.Contains(note, "type: session") || !strings.Contains(note, "s2o-m1") {
		t.Fatalf("unexpected raw note:\n%s", note)
	}
	projectNote := filepath.Join(vault, "02-Projects", "demo.md")
	pb, err := os.ReadFile(projectNote)
	if err != nil {
		t.Fatalf("project note missing: %v", err)
	}
	if !strings.Contains(string(pb), "pi-old") || !strings.Contains(string(pb), "Go") {
		t.Fatalf("project note missing session/concept:\n%s", pb)
	}
	// Approving again is idempotent.
	ap2, err := a.HistoryApprove("pi-old")
	if err != nil {
		t.Fatal(err)
	}
	if !ap2.AlreadyApproved {
		t.Fatalf("expected already approved on second approve: %+v", ap2)
	}

	// Override: assistant message exclusion updates the managed note.
	ov, err := a.OverrideMessage("pi-old", "m2", "exclude", "remove noisy answer")
	if err != nil {
		t.Fatalf("OverrideMessage: %v", err)
	}
	if !ov.NoteUpdated {
		t.Fatalf("expected note update: %+v", ov)
	}
	noteBytes, _ = os.ReadFile(filepath.Join(vault, filepath.FromSlash(ap.RawPath)))
	if strings.Contains(string(noteBytes), "s2o-m2") {
		t.Fatalf("excluded assistant message still present:\n%s", noteBytes)
	}
	if _, err := a.OverrideMessage("pi-old", "m1", "exclude", ""); err == nil {
		t.Fatalf("excluding user message should fail")
	}
	// Re-include restores the message.
	if _, err := a.OverrideMessage("pi-old", "m2", "include", ""); err != nil {
		t.Fatal(err)
	}
	noteBytes, _ = os.ReadFile(filepath.Join(vault, filepath.FromSlash(ap.RawPath)))
	if !strings.Contains(string(noteBytes), "s2o-m2") {
		t.Fatalf("re-included message missing")
	}
	// Concept override exclude then include.
	ovc, err := a.OverrideConcept("pi-old", "go", "exclude", "noise")
	if err != nil {
		t.Fatalf("OverrideConcept: %v", err)
	}
	if !ovc.NoteUpdated || ovc.Target != "go" {
		t.Fatalf("unexpected concept override: %+v", ovc)
	}
	noteBytes, _ = os.ReadFile(filepath.Join(vault, filepath.FromSlash(ap.RawPath)))
	if strings.Contains(string(noteBytes), "[[04-Technologies/Go") {
		t.Fatalf("excluded concept still linked:\n%s", noteBytes)
	}
	if _, err := a.OverrideConcept("pi-old", "go", "include", ""); err != nil {
		t.Fatal(err)
	}

	// New session after init baseline is trusted and archived on scan.
	newCreated := time.Now().UTC().Add(5 * time.Second)
	writePiSession(t, piRoot, "new-pi.jsonl", "pi-new", projectDir, newCreated, []piMsg{
		{id: "n1", role: "user", text: "New question about Docker and SQLite", at: newCreated.Add(time.Second)},
		{id: "n1b", role: "user", text: "Second question about Docker", at: newCreated.Add(2 * time.Second)},
		{id: "n1c", role: "user", text: "Third question about SQLite", at: newCreated.Add(3 * time.Second)},
		{id: "n2", role: "assistant", text: "Use SQLite with Docker", at: newCreated.Add(4 * time.Second)},
	}, nil)
	ro2, err := OpenReadOnly(configPath)
	if err != nil {
		t.Fatal(err)
	}
	prev2, err := ro2.Scan(true)
	if err != nil {
		t.Fatal(err)
	}
	if prev2.Archived != 1 {
		t.Fatalf("preview should see one new archive: %+v", prev2)
	}
	ro2.Close()
	if _, err := os.Stat(filepath.Join(vault, filepath.FromSlash(expectedRawRel("pi", "pi-new", projectDir, "New question about Docker and SQLite", newCreated)))); !os.IsNotExist(err) {
		t.Fatalf("preview must not write new note")
	}
	scan2, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scan2.Archived != 1 || scan2.Conflicts != 0 {
		t.Fatalf("unexpected second scan: %+v", scan2)
	}
	newRaw := filepath.Join(vault, filepath.FromSlash(expectedRawRel("pi", "pi-new", projectDir, "New question about Docker and SQLite", newCreated)))
	nb, err := os.ReadFile(newRaw)
	if err != nil {
		t.Fatalf("new raw note missing: %v", err)
	}
	if !strings.Contains(string(nb), "New question about Docker and SQLite") {
		t.Fatalf("new note content missing:\n%s", nb)
	}
	// Rescan is unchanged (approved pi-old + archived dsh-old + archived pi-new).
	scan3, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scan3.Unchanged != 3 || scan3.PendingHistory != 0 || scan3.Archived != 0 || scan3.Updated != 0 {
		t.Fatalf("unexpected idempotent scan: %+v", scan3)
	}

	// Append a new message to new session source; scan updates same fixed path.
	writePiSession(t, piRoot, "new-pi.jsonl", "pi-new", projectDir, newCreated, []piMsg{
		{id: "n1", role: "user", text: "New question about Docker and SQLite", at: newCreated.Add(time.Second)},
		{id: "n1b", role: "user", text: "Second question about Docker", at: newCreated.Add(2 * time.Second)},
		{id: "n1c", role: "user", text: "Third question about SQLite", at: newCreated.Add(3 * time.Second)},
		{id: "n2", role: "assistant", text: "Use SQLite with Docker", at: newCreated.Add(4 * time.Second)},
		{id: "n3", role: "user", text: "And about Go migrations", at: newCreated.Add(5 * time.Second)},
	}, nil)
	scan4, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scan4.Updated != 1 {
		t.Fatalf("expected source update: %+v", scan4)
	}
	nb, _ = os.ReadFile(newRaw)
	if !strings.Contains(string(nb), "And about Go migrations") || !strings.Contains(string(nb), "s2o-n3") {
		t.Fatalf("updated note missing message:\n%s", nb)
	}

	// Manual edit conflict: scan refuses overwrite; sync refuses.
	originalNew := append([]byte(nil), nb...)
	writePiSession(t, piRoot, "new-pi.jsonl", "pi-new", projectDir, newCreated, []piMsg{
		{id: "n1", role: "user", text: "New question about Docker and SQLite", at: newCreated.Add(time.Second)},
		{id: "n1b", role: "user", text: "Second question about Docker", at: newCreated.Add(2 * time.Second)},
		{id: "n1c", role: "user", text: "Third question about SQLite", at: newCreated.Add(3 * time.Second)},
		{id: "n2", role: "assistant", text: "Use SQLite with Docker", at: newCreated.Add(4 * time.Second)},
		{id: "n3", role: "user", text: "And about Go migrations plus Redis", at: newCreated.Add(5 * time.Second)},
	}, nil)
	mustWriteFile(t, newRaw, append(append([]byte(nil), originalNew...), []byte("\nmanual edit by user\n")...))
	scanConflict, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scanConflict.Conflicts == 0 {
		t.Fatalf("expected manual edit conflict: %+v", scanConflict)
	}
	afterConflict, _ := os.ReadFile(newRaw)
	if !strings.Contains(string(afterConflict), "manual edit by user") {
		t.Fatalf("scan overwrote manual edit")
	}
	if _, err := a.Sync(context.Background(), "should fail"); err == nil {
		t.Fatalf("sync should refuse manual edit conflict")
	}
	// Restore managed note and rescan to update.
	mustWriteFile(t, newRaw, originalNew)
	scanRestored, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scanRestored.Updated != 1 || scanRestored.Conflicts != 0 {
		t.Fatalf("expected update after restoring note: %+v", scanRestored)
	}

	// Git sync setup: bare remote + vault repo initialized before first s2o sync.
	remote := filepath.Join(tmp, "remote.git")
	setupRepo(t, tmp, vault, remote)
	// Add unrelated user file: sync must not commit it.
	mustWriteFile(t, filepath.Join(vault, "unrelated.txt"), []byte("keep me out of s2o commits\n"))
	sres, err := a.Sync(context.Background(), "s2o test sync")
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if sres.Status != "pushed" || !sres.Committed || !sres.Pushed || sres.Commit == "" {
		t.Fatalf("unexpected sync result: %+v", sres)
	}
	// Remote should contain managed notes and project note, but not unrelated file.
	tree := runGit(t, remote, "ls-tree", "-r", "--name-only", "main")
	if !strings.Contains(tree, "02-Projects/demo.md") || !strings.Contains(tree, "raw-sessions/") {
		t.Fatalf("remote missing managed notes:\n%s", tree)
	}
	if strings.Contains(tree, "unrelated.txt") {
		t.Fatalf("remote unexpectedly contains unrelated file:\n%s", tree)
	}
	// Second sync with no changes is up-to-date.
	sres2, err := a.Sync(context.Background(), "no changes")
	if err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if sres2.Status != "up_to_date" || sres2.Committed || sres2.Pushed {
		t.Fatalf("unexpected idempotent sync: %+v", sres2)
	}
	// Status shows counts + latest git txn.
	status, err := a.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.StatusCounts["archived"] != 2 || status.StatusCounts["approved_history"] != 1 || status.StatusCounts["pending_history"] != 0 {
		t.Fatalf("unexpected status counts: %+v", status.StatusCounts)
	}
	if status.LatestGitTxn == nil || status.LatestGitTxn.Status != "up_to_date" {
		t.Fatalf("unexpected latest txn: %+v", status.LatestGitTxn)
	}
	a.Close()
}
