package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/redact"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

func TestP1BForkGrantExclusionTamperAndRebuild(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 8, 1, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "parent.jsonl", "pi-parent", e.projectDir, created, []piMsg{
		{id: "p1", role: "user", text: "Parent question one", at: created.Add(time.Second)},
		{id: "p2", role: "assistant", text: "Parent answer one", at: created.Add(2 * time.Second)},
		{id: "p3", role: "user", text: "Parent question two", at: created.Add(3 * time.Second)},
		{id: "p4", role: "user", text: "Parent question three", at: created.Add(4 * time.Second)},
	}, nil)
	forkCreated := created.Add(time.Hour)
	writePiSession(t, e.piRoot, "fork.jsonl", "pi-fork", e.projectDir, forkCreated, []piMsg{
		{id: "f-inherited-user", role: "user", text: "Inherited question secret", at: forkCreated.Add(time.Second)},
		{id: "f-inherited-assistant", role: "assistant", text: "Inherited answer secret", at: forkCreated.Add(2 * time.Second)},
		{id: "f-u1", role: "user", text: "Fork kept question one", at: forkCreated.Add(3 * time.Second)},
		{id: "f-u2", role: "user", text: "Fork kept question two", at: forkCreated.Add(4 * time.Second)},
		{id: "f-u3", role: "user", text: "Fork kept question three", at: forkCreated.Add(5 * time.Second)},
	}, map[string]any{"parentSession": "pi-parent"})

	a := e.initApp(t)
	res, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Archived != 1 {
		t.Fatalf("unauthorized fork should not archive: %+v", res)
	}
	if _, err := a.Store.GetSessionBySource("pi", "pi-fork"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unauthorized fork unexpectedly indexed: %v", err)
	}
	if len(res.Issues) == 0 {
		t.Fatalf("unauthorized fork should be reported: %+v", res)
	}
	grant, err := a.GrantFork("pi-fork", "", 2, "reviewed fork boundary")
	if err != nil {
		t.Fatalf("GrantFork: %v", err)
	}
	if grant.KeptMessages != 3 || grant.Grant.ParentSession != "pi-parent" || grant.Grant.PrefixDigest == "" {
		t.Fatalf("unexpected grant: %+v", grant)
	}
	res, err = a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Archived != 1 {
		t.Fatalf("granted fork should archive: %+v", res)
	}
	fork, err := a.Store.GetSessionBySource("pi", "pi-fork")
	if err != nil {
		t.Fatal(err)
	}
	if fork.ParentSession != "pi-parent" || fork.OwnerEpoch != 1 || fork.OwnerDeviceID != a.deviceID() || fork.OwnerInstallID != a.installID() {
		t.Fatalf("fork metadata mismatch: %+v", fork)
	}
	msgs, err := a.Store.ListMessages(fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("fork should keep 3 messages, got %d", len(msgs))
	}
	notePath := filepath.Join(e.vault, filepath.FromSlash(fork.RawPath))
	noteBytes, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	note := string(noteBytes)
	if strings.Contains(note, "Inherited question secret") || strings.Contains(note, "Inherited answer secret") {
		t.Fatalf("inherited prefix leaked into fork note:\n%s", note)
	}
	for _, want := range []string{"Fork kept question one", "Fork kept question two", "Fork kept question three", "parent_session"} {
		if !strings.Contains(note, want) {
			t.Fatalf("note missing %q:\n%s", want, note)
		}
	}
	block, _, err := render.ParseManagementBlock(note)
	if err != nil {
		t.Fatalf("ParseManagementBlock: %v", err)
	}
	if block.ParentSession != "pi-parent" || block.SourceKind != string(model.KindFork) || len(block.Messages) != 3 {
		t.Fatalf("unexpected management block: %+v", block)
	}
	blockJSON, jerr := json.Marshal(block)
	if jerr != nil {
		t.Fatal(jerr)
	}
	if strings.Contains(string(blockJSON), e.piRoot) || strings.Contains(string(blockJSON), e.configPath) {
		t.Fatalf("management block leaked absolute local path: %s", blockJSON)
	}
	// Rules check must honor fork exclusion, otherwise every fork would look changed.
	rep, err := a.CheckRules()
	if err != nil {
		t.Fatalf("CheckRules: %v", err)
	}
	if rep.Hits != 0 {
		t.Fatalf("unchanged fork reported as rules hit: %+v", rep)
	}

	// Tampered body with a stale digest must be rejected by note parsing.
	tampered := strings.Replace(note, "Fork kept question one", "Fork tampered question", 1)
	if tampered == note {
		t.Fatal("test note replacement did not happen")
	}
	if _, _, err := render.ParseManagementBlock(tampered); err == nil {
		if _, err := render.ParseRawNote(tampered); err == nil {
			t.Fatal("tampered digest should be rejected")
		}
	}
	mustWriteFile(t, notePath, []byte(note))

	// Drop the derived index while preserving local-only fork grants, then rebuild
	// using only notes + read-only sources. Backup must be created before replace.
	if err := a.Store.ReplaceDerivedIndex(nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.GetSessionBySource("pi", "pi-fork"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("derived index should be empty before rebuild: %v", err)
	}
	backup := filepath.Join(e.configPath, "..", "state.backup-test.db")
	prev, err := a.RebuildPreview(backup)
	if err != nil {
		t.Fatalf("RebuildPreview: %v", err)
	}
	if prev.Reconciled != 2 || prev.NewSessions != 2 || len(prev.Withheld) != 0 || prev.PendingGitTxn != 0 {
		t.Fatalf("unexpected rebuild preview: %+v", prev)
	}
	out, err := a.Rebuild(true, backup)
	if err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if out.Preview || out.Reconciled != 2 {
		t.Fatalf("unexpected rebuild result: %+v", out)
	}
	if st, err := os.Stat(backup); err != nil || st.Size() == 0 {
		t.Fatalf("backup missing: %v", err)
	}
	rebuilt, err := a.Store.GetSessionBySource("pi", "pi-fork")
	if err != nil {
		t.Fatal(err)
	}
	rebuiltMsgs, err := a.Store.ListMessages(rebuilt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rebuiltMsgs) != 3 || rebuilt.ParentSession != "pi-parent" || rebuilt.RawPath != fork.RawPath {
		t.Fatalf("unexpected rebuilt fork: %+v msgs=%d", rebuilt, len(rebuiltMsgs))
	}
	afterBytes, err := os.ReadFile(notePath)
	if err != nil || string(afterBytes) != note {
		t.Fatalf("rebuild must not modify notes: %v", err)
	}
	// A second rebuild is a no-op and must not create duplicate notes/sessions.
	second, err := a.RebuildPreview(backup)
	if err != nil {
		t.Fatal(err)
	}
	if second.NewSessions != 0 || second.ChangedSessions != 0 || second.Reconciled != 2 {
		t.Fatalf("rebuild not idempotent: %+v", second)
	}
	a.Close()
}

func TestP1BTransferPreviewConfirmAndOldOwnerReadOnly(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 8, 2, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "transfer.jsonl", "pi-transfer", e.projectDir, created, []piMsg{
		{id: "t1", role: "user", text: "Transfer question one", at: created.Add(time.Second)},
		{id: "t2", role: "user", text: "Transfer question two", at: created.Add(2 * time.Second)},
		{id: "t3", role: "user", text: "Transfer question three", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	res, err := a.Scan(false)
	if err != nil || res.Archived != 1 {
		t.Fatalf("scan: %+v err=%v", res, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-transfer")
	if err != nil {
		t.Fatal(err)
	}
	// Avoid needing a real Git remote for this unit test; remote checks are
	// exercised separately by gitsync tests.
	a.Cfg.Git.Remote = ""
	req := TransferRequest{SessionKey: "pi-transfer", ToDeviceID: "target-device", ToInstallID: "target-install", Reason: "move to workstation"}
	pv, err := a.TransferPreview(req)
	if err != nil {
		t.Fatalf("TransferPreview: %v", err)
	}
	if !pv.Ready || pv.FromEpoch != 1 || pv.ToEpoch != 2 || len(pv.Blockers) != 0 {
		t.Fatalf("preview not ready: %+v", pv)
	}
	// Offline flag without explicit acknowledgment must block.
	bad := req
	bad.OldDeviceOffline = true
	pvBad, err := a.TransferPreview(bad)
	if err != nil {
		t.Fatal(err)
	}
	if pvBad.Ready || len(pvBad.Blockers) == 0 {
		t.Fatalf("offline without ack should block: %+v", pvBad)
	}
	// Preview must not change the note or index.
	req.Confirm = true
	notePath := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	before, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.Transfer(req)
	if err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if !resp.Applied || resp.TransferID == 0 {
		t.Fatalf("transfer not applied: %+v", resp)
	}
	after, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) == string(after) {
		t.Fatal("transfer should update ownership metadata in note")
	}
	block, _, err := render.ParseManagementBlock(string(after))
	if err != nil {
		t.Fatal(err)
	}
	if block.OwnerDeviceID != "target-device" || block.OwnerInstallID != "target-install" || block.OwnerEpoch != 2 {
		t.Fatalf("note ownership not transferred: %+v", block)
	}
	updated, err := a.Store.GetSessionBySource("pi", "pi-transfer")
	if err != nil {
		t.Fatal(err)
	}
	if updated.OwnerDeviceID != "target-device" || updated.OwnerInstallID != "target-install" || updated.OwnerEpoch != 2 {
		t.Fatalf("index ownership not transferred: %+v", updated)
	}
	// The old installation must now treat the note as read-only and not rewrite it.
	preview, err := a.Scan(true)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Conflicts == 0 {
		t.Fatalf("old owner should hit ownership conflict: %+v", preview)
	}
	afterScan, err := os.ReadFile(notePath)
	if err != nil || string(afterScan) != string(after) {
		t.Fatalf("old owner must not rewrite transferred note: %v", err)
	}
}

func TestP1BRulesChangeBlocksPublishUntilReviewed(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 8, 3, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "rules.jsonl", "pi-rules", e.projectDir, created, []piMsg{
		{id: "r1", role: "user", text: "Please keep TOPSECRET-123456 safe", at: created.Add(time.Second)},
		{id: "r2", role: "user", text: "Second rules question", at: created.Add(2 * time.Second)},
		{id: "r3", role: "user", text: "Third rules question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	res, err := a.Scan(false)
	if err != nil || res.Archived != 1 {
		t.Fatalf("scan: %+v err=%v", res, err)
	}
	rulesV2 := filepath.Join(e.tmp, "rules-v2.yaml")
	mustWriteFile(t, rulesV2, []byte("version: \"2\"\nrules:\n  - id: TOPSECRET\n    pattern: 'TOPSECRET-[0-9]+'\n    replacement: '[REDACTED:TOPSECRET]'\n"))
	eng, err := redact.LoadEngine(rulesV2)
	if err != nil {
		t.Fatal(err)
	}
	a.Rules = eng
	rep, err := a.CheckRules()
	if err != nil {
		t.Fatal(err)
	}
	if rep.Scanned != 1 || rep.Hits != 1 || rep.Retained != 1 || rep.Changed != 1 {
		t.Fatalf("rules change should hit existing note: %+v", rep)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-rules")
	if err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	before, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if scan.RulesHits != 1 || scan.RulesRetained != 1 || scan.Updated != 0 {
		t.Fatalf("hit must retain old note under new rules: %+v", scan)
	}
	after, err := os.ReadFile(notePath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("retained note must not be rewritten: %v", err)
	}
	if _, err := a.Sync(t.Context(), "must be blocked"); err == nil || !strings.Contains(err.Error(), "redaction rules changed") {
		t.Fatalf("sync should be blocked by unresolved rules change, got %v", err)
	}
	// After reverting to the rules version that produced the note, publish is no longer blocked.
	a.Rules = redact.DefaultEngine()
	if unresolved, err := a.unresolvedRuleHashes(); err != nil || len(unresolved) != 0 {
		t.Fatalf("reverted rules should resolve retained session: %v err=%v", unresolved, err)
	}
}

func TestP1BExtraSourcesDispatchAndUnsupportedNonBlocking(t *testing.T) {
	e := setupRegressionEnv(t)
	extraRoot := filepath.Join(t.TempDir(), "extra-pi")
	created := time.Date(2025, 8, 4, 9, 0, 0, 0, time.UTC)
	writePiSession(t, extraRoot, "extra.jsonl", "pi-extra", e.projectDir, created, []piMsg{
		{id: "x1", role: "user", text: "Extra source question one", at: created.Add(time.Second)},
		{id: "x2", role: "user", text: "Extra source question two", at: created.Add(2 * time.Second)},
		{id: "x3", role: "user", text: "Extra source question three", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	a.Cfg.Sources.ExtraSources = []config.ExtraSource{
		{Agent: "pi", Root: extraRoot},
		{Agent: "agy", Root: filepath.Join(t.TempDir(), "agy-unverified")},
	}
	res, err := a.Scan(false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Archived != 1 {
		t.Fatalf("extra pi source should be archived: %+v", res)
	}
	if _, err := a.Store.GetSessionBySource("pi", "pi-extra"); err != nil {
		t.Fatalf("extra session missing from store: %v", err)
	}
	foundUnsupported := false
	for _, iss := range res.Issues {
		if iss.Agent == "agy" && strings.Contains(iss.Message, "unsupported source adapter") {
			foundUnsupported = true
		}
	}
	if !foundUnsupported {
		t.Fatalf("unsupported extra source should report issue without blocking: %+v", res.Issues)
	}
}
