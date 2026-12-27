package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/store"
)

func runScheduledScanAt(t *testing.T, a *App, at time.Time) *ScanResult {
	t.Helper()
	a.Now = func() time.Time { return at }
	res, err := a.ScanWithOptions(false, ScanOptions{Scheduled: true})
	if err != nil {
		t.Fatalf("scheduled scan at %s: %v", at.Format(time.RFC3339), err)
	}
	return res
}

func activityTestMessages(created time.Time, extras ...string) []piMsg {
	msgs := []piMsg{
		{id: "u1", role: "user", text: "First user message", at: created.Add(time.Second)},
		{id: "a1", role: "assistant", text: "Assistant answer", at: created.Add(2 * time.Second)},
		{id: "u2", role: "user", text: "Second user message", at: created.Add(3 * time.Second)},
		{id: "u3", role: "user", text: "Third user message", at: created.Add(4 * time.Second)},
	}
	for i, text := range extras {
		msgs = append(msgs, piMsg{
			id:   "u-extra-" + string(rune('a'+i)),
			role: "user",
			text: text,
			at:   created.Add(time.Duration(5+i) * time.Second),
		})
	}
	return msgs
}

func TestScheduledScanWaitsForIdleThenArchivesAndUpdates(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	writePiSession(t, e.piRoot, "2025-pi-idle.jsonl", "pi-idle", e.projectDir, created, activityTestMessages(created), nil)
	a := e.initApp(t)
	defer a.Close()

	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	res := runScheduledScanAt(t, a, base)
	if res.Archived != 0 || res.WaitingActivity != 1 || !res.Scheduled {
		t.Fatalf("first scheduled scan res=%+v", res)
	}
	act, err := a.Store.GetSessionActivity("pi", "pi-idle")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityActive {
		t.Fatalf("first activity state=%q want active", act.State)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-idle")
	if err != nil {
		t.Fatalf("baseline session row should exist: %v", err)
	}
	if sess.Status != store.StatusPendingHistory {
		t.Fatalf("session before idle status=%q want pending_history", sess.Status)
	}
	if n := countRawMarkdown(t, e.rawDir); n != 0 {
		t.Fatalf("raw notes before idle=%d want 0", n)
	}

	for i := 1; i <= 5; i++ {
		res = runScheduledScanAt(t, a, base.Add(time.Duration(i*5)*time.Minute))
		if res.Archived != 0 || res.WaitingActivity != 1 {
			t.Fatalf("scan %d before idle res=%+v", i, res)
		}
	}
	// Exactly 30 minutes unchanged: the session becomes eligible.
	res = runScheduledScanAt(t, a, base.Add(30*time.Minute))
	if res.Archived != 1 || res.WaitingActivity != 0 || res.Conflicts != 0 {
		t.Fatalf("scan at idle boundary res=%+v", res)
	}
	act, err = a.Store.GetSessionActivity("pi", "pi-idle")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityIdle || act.NeedsReview {
		t.Fatalf("idle activity=%+v", act)
	}
	sess, err = a.Store.GetSessionBySource("pi", "pi-idle")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != store.StatusArchived {
		t.Fatalf("session status=%q want archived", sess.Status)
	}
	rawPath := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	note, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "Third user message") {
		t.Fatalf("archived note missing initial content:\n%s", note)
	}
	oldHash := sess.SourceHash

	// New activity invalidates idle stability; the old note must remain untouched
	// until a fresh 30-minute idle window completes.
	writePiSession(t, e.piRoot, "2025-pi-idle.jsonl", "pi-idle", e.projectDir, created,
		append(activityTestMessages(created), piMsg{id: "u4", role: "user", text: "Fourth user message", at: created.Add(30 * time.Second)}), nil)
	res = runScheduledScanAt(t, a, base.Add(35*time.Minute))
	if res.Updated != 0 || res.WaitingActivity != 1 {
		t.Fatalf("changed session res=%+v", res)
	}
	act, err = a.Store.GetSessionActivity("pi", "pi-idle")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityActive {
		t.Fatalf("changed activity state=%q want active", act.State)
	}
	note, err = os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(note), "Fourth user message") {
		t.Fatalf("active session updated old note immediately:\n%s", note)
	}
	sess, err = a.Store.GetSessionBySource("pi", "pi-idle")
	if err != nil {
		t.Fatal(err)
	}
	if sess.SourceHash != oldHash {
		t.Fatal("stored session source hash changed before idle")
	}

	for i := 1; i <= 5; i++ {
		res = runScheduledScanAt(t, a, base.Add(35*time.Minute+time.Duration(i*5)*time.Minute))
		if res.Updated != 0 || res.WaitingActivity != 1 {
			t.Fatalf("post-change scan %d res=%+v", i, res)
		}
	}
	res = runScheduledScanAt(t, a, base.Add(65*time.Minute))
	if res.Updated != 1 || res.WaitingActivity != 0 || res.Conflicts != 0 {
		t.Fatalf("updated idle scan res=%+v", res)
	}
	note, err = os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "Fourth user message") {
		t.Fatalf("updated note missing new content:\n%s", note)
	}
	act, err = a.Store.GetSessionActivity("pi", "pi-idle")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityIdle {
		t.Fatalf("final activity state=%q want idle", act.State)
	}
}

func TestActivityClosedConfirmationResolvesSourceBeforeFirstScan(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	writePiSession(t, e.piRoot, "2025-pi-closed.jsonl", "pi-closed", e.projectDir, created, activityTestMessages(created), nil)
	a := e.initApp(t)
	defer a.Close()

	baseSess, err := a.Store.GetSessionBySource("pi", "pi-closed")
	if err != nil || baseSess.Status != store.StatusPendingHistory {
		t.Fatalf("baseline session=%+v err=%v", baseSess, err)
	}
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return base }
	confirm, err := a.ConfirmSessionClosed("pi-closed", "session finished", "tester")
	if err != nil {
		t.Fatalf("ConfirmSessionClosed before scan: %v", err)
	}
	if confirm.SourceID != "pi-closed" || confirm.Agent != "pi" || confirm.State != store.ActivityClosed || confirm.SessionID != baseSess.ID {
		t.Fatalf("confirm result=%+v want baseline session %d", confirm, baseSess.ID)
	}
	act, err := a.Store.GetSessionActivity("pi", "pi-closed")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityClosed || act.ClosedBy != "tester" || act.ClosedReason != "session finished" {
		t.Fatalf("confirmed activity=%+v", act)
	}

	// A trusted close archives immediately without waiting for the idle window.
	res := runScheduledScanAt(t, a, base.Add(time.Minute))
	if res.Archived != 1 || res.WaitingActivity != 0 {
		t.Fatalf("closed scheduled scan res=%+v", res)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-closed")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != store.StatusArchived {
		t.Fatalf("closed session status=%q want archived", sess.Status)
	}
	rawFull := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	oldNote, err := os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}

	// Changing the source invalidates the close binding and reopens observation.
	writePiSession(t, e.piRoot, "2025-pi-closed.jsonl", "pi-closed", e.projectDir, created,
		append(activityTestMessages(created), piMsg{id: "u4", role: "user", text: "After close", at: created.Add(30 * time.Second)}), nil)
	res = runScheduledScanAt(t, a, base.Add(5*time.Minute))
	if res.Updated != 0 || res.Archived != 0 || res.WaitingActivity != 1 || res.ActivityReview != 0 {
		t.Fatalf("invalidated close scan res=%+v", res)
	}
	act, err = a.Store.GetSessionActivity("pi", "pi-closed")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityActive || act.ClosedAt != "" || act.ClosedSourceHash != "" {
		t.Fatalf("invalidated activity=%+v", act)
	}
	newNote, err := os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	if string(newNote) != string(oldNote) {
		t.Fatal("old note changed when close invalidated")
	}

	// Confirming a stored session resolves it from state and uses its session ID.
	a.Now = func() time.Time { return base.Add(6 * time.Minute) }
	confirm, err = a.ConfirmSessionClosed("pi-closed", "finished again", "tester")
	if err != nil {
		t.Fatalf("ConfirmSessionClosed stored session: %v", err)
	}
	if confirm.SessionID != sess.ID {
		t.Fatalf("confirm session id=%d want %d", confirm.SessionID, sess.ID)
	}
	res = runScheduledScanAt(t, a, base.Add(7*time.Minute))
	if res.Updated != 1 {
		t.Fatalf("closed update res=%+v", res)
	}
	newNote, err = os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(newNote), "After close") {
		t.Fatalf("updated note missing post-close content:\n%s", newNote)
	}
}

func TestScheduledScanStrictRequiresAllowBeforeArchive(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	writePiSession(t, e.piRoot, "2025-pi-strict.jsonl", "pi-strict", e.projectDir, created, activityTestMessages(created), nil)
	a := e.initApp(t)
	defer a.Close()
	a.Cfg.Activity.Strict = true

	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var res *ScanResult
	for i := 0; i <= 6; i++ {
		res = runScheduledScanAt(t, a, base.Add(time.Duration(i*5)*time.Minute))
	}
	if res.Archived != 0 || res.WaitingStrict != 1 || res.WaitingActivity != 0 {
		t.Fatalf("strict scan at idle res=%+v", res)
	}
	act, err := a.Store.GetSessionActivity("pi", "pi-strict")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityIdle || act.IdleAllowed {
		t.Fatalf("strict idle activity=%+v", act)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-strict")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Status != store.StatusPendingHistory {
		t.Fatalf("strict idle session status=%q want pending_history", sess.Status)
	}
	if n := countRawMarkdown(t, e.rawDir); n != 0 {
		t.Fatalf("strict idle should write no raw notes: %d", n)
	}

	a.Now = func() time.Time { return base.Add(30 * time.Minute) }
	allow, err := a.AllowSessionIdle("pi-strict", "user reviewed", "tester")
	if err != nil {
		t.Fatalf("AllowSessionIdle before archive: %v", err)
	}
	if !allow.Allowed || allow.SessionID != sess.ID || allow.State != store.ActivityIdle {
		t.Fatalf("allow result=%+v want session %d", allow, sess.ID)
	}
	res = runScheduledScanAt(t, a, base.Add(35*time.Minute))
	if res.Archived != 1 || res.WaitingStrict != 0 {
		t.Fatalf("post-allow scan res=%+v", res)
	}
	act, err = a.Store.GetSessionActivity("pi", "pi-strict")
	if err != nil {
		t.Fatal(err)
	}
	if act.State != store.ActivityIdle || !act.IdleAllowed {
		t.Fatalf("allowed activity=%+v", act)
	}
}

func TestScheduledScanMessageLossRequiresReviewUntilAllow(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	original := []piMsg{
		{id: "u1", role: "user", text: "One", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Two", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Three", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Four", at: created.Add(4 * time.Second)},
	}
	writePiSession(t, e.piRoot, "2025-pi-loss.jsonl", "pi-loss", e.projectDir, created, original, nil)
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("manual scan res=%+v err=%v", res, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-loss")
	if err != nil {
		t.Fatal(err)
	}
	rawFull := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	oldNote, err := os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}

	// Bind a closed snapshot so the scheduled scan has a prior set of message
	// identities to compare against, then remove u2 while keeping enough user
	// messages to pass the minimum-user filter.
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return base }
	if _, err := a.ConfirmSessionClosed("pi-loss", "original snapshot", "tester"); err != nil {
		t.Fatalf("ConfirmSessionClosed: %v", err)
	}
	truncated := []piMsg{
		{id: "u1", role: "user", text: "One", at: created.Add(time.Second)},
		{id: "u3", role: "user", text: "Three", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Four", at: created.Add(4 * time.Second)},
		{id: "u5", role: "user", text: "Replacement five", at: created.Add(5 * time.Second)},
	}
	writePiSession(t, e.piRoot, "2025-pi-loss.jsonl", "pi-loss", e.projectDir, created, truncated, nil)
	res := runScheduledScanAt(t, a, base.Add(time.Minute))
	if res.ActivityReview != 1 || res.Updated != 0 || res.WaitingActivity != 0 {
		t.Fatalf("truncated scan res=%+v", res)
	}
	act, err := a.Store.GetSessionActivity("pi", "pi-loss")
	if err != nil {
		t.Fatal(err)
	}
	if !act.NeedsReview || act.State != store.ActivityObserving {
		t.Fatalf("truncated activity=%+v", act)
	}
	note, err := os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	if string(note) != string(oldNote) {
		t.Fatal("note changed while review is pending")
	}

	// Lots of idle time and further scans must not silently clear review.
	for i := 1; i <= 8; i++ {
		res = runScheduledScanAt(t, a, base.Add(time.Duration(i*5)*time.Minute))
		if res.ActivityReview != 1 || res.Updated != 0 {
			t.Fatalf("review scan %d res=%+v", i, res)
		}
	}
	act, err = a.Store.GetSessionActivity("pi", "pi-loss")
	if err != nil {
		t.Fatal(err)
	}
	if !act.NeedsReview {
		t.Fatalf("review cleared without explicit allow: %+v", act)
	}

	a.Now = func() time.Time { return base.Add(40 * time.Minute) }
	allow, err := a.AllowSessionIdle("pi-loss", "checked diff", "tester")
	if err != nil {
		t.Fatalf("AllowSessionIdle review: %v", err)
	}
	if allow.SessionID != sess.ID || !allow.Allowed {
		t.Fatalf("allow result=%+v want session %d", allow, sess.ID)
	}
	res = runScheduledScanAt(t, a, base.Add(45*time.Minute))
	if res.Updated != 1 || res.ActivityReview != 0 {
		t.Fatalf("post-allow update res=%+v", res)
	}
	note, err = os.ReadFile(rawFull)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "Replacement five") || !strings.Contains(string(note), "One") {
		t.Fatalf("updated note after allow unexpected:\n%s", note)
	}
}

func TestEvaluateActivityGapAndClockRollbackResetWindow(t *testing.T) {
	a := &App{Cfg: &config.Config{
		Schedule: config.ScheduleConfig{IntervalMinutes: 5, IdleMinutes: 30},
		Activity: config.ActivityConfig{StartupGraceSeconds: 120, PollSeconds: 60},
	}}
	ref := model.SessionRef{Agent: "pi", SourceID: "eval-1", SourcePath: "/tmp/eval-1.jsonl"}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ps := &PreparedSession{Messages: []PreparedMessage{
		{ID: "m1", Role: "user", RedactedText: "one", Time: t0},
		{ID: "m2", Role: "assistant", RedactedText: "two", Time: t0.Add(time.Second)},
	}}
	prev, dec := a.evaluateActivity(nil, ref, ps, "demo", t0)
	if prev.State != store.ActivityActive || dec.Ready || prev.LastChangeAt != formatActivityTime(t0) {
		t.Fatalf("initial activity=%+v dec=%+v", prev, dec)
	}

	// Continuous observation keeps the original stability start.
	prev = mustEvaluate(t, a, prev, ref, ps, "demo", t0.Add(5*time.Minute))
	if prev.LastChangeAt != formatActivityTime(t0) {
		t.Fatalf("continuous scan moved LastChangeAt=%s", prev.LastChangeAt)
	}

	// A gap longer than 2*interval + startup_grace restarts the window.
	tGap := t0.Add(20 * time.Minute)
	prev = mustEvaluate(t, a, prev, ref, ps, "demo", tGap)
	if prev.State != store.ActivityActive || prev.LastChangeAt != formatActivityTime(tGap) {
		t.Fatalf("gap activity=%+v want new start at gap time", prev)
	}

	// Clock rollback also restarts the window rather than trusting stale state.
	tRollback := t0.Add(10 * time.Minute)
	prev = mustEvaluate(t, a, prev, ref, ps, "demo", tRollback)
	if prev.State != store.ActivityActive || prev.LastChangeAt != formatActivityTime(tRollback) {
		t.Fatalf("rollback activity=%+v want new start at rollback time", prev)
	}

	// Idle at exactly the threshold with a recent observation is ready.
	prev.LastSeenAt = formatActivityTime(tRollback.Add(25 * time.Minute))
	prev.LastChangeAt = formatActivityTime(tRollback)
	now := tRollback.Add(30 * time.Minute)
	cur, dec := a.evaluateActivity(prev, ref, ps, "demo", now)
	if !dec.Ready || cur.State != store.ActivityIdle || dec.StrictBlocked {
		t.Fatalf("idle threshold cur=%+v dec=%+v", cur, dec)
	}

	// One second before the threshold is not idle.
	prev.LastSeenAt = formatActivityTime(tRollback.Add(29 * time.Minute))
	before := tRollback.Add(30*time.Minute - time.Second)
	cur, dec = a.evaluateActivity(prev, ref, ps, "demo", before)
	if dec.Ready || cur.State == store.ActivityIdle {
		t.Fatalf("pre-threshold cur=%+v dec=%+v", cur, dec)
	}
}

func mustEvaluate(t *testing.T, a *App, prev *store.SessionActivity, ref model.SessionRef, ps *PreparedSession, project string, now time.Time) *store.SessionActivity {
	t.Helper()
	cur, _ := a.evaluateActivity(prev, ref, ps, project, now)
	return cur
}

func TestEvaluateActivityReviewPersistenceAndMissingIDs(t *testing.T) {
	a := &App{Cfg: &config.Config{
		Schedule: config.ScheduleConfig{IntervalMinutes: 5, IdleMinutes: 30},
		Activity: config.ActivityConfig{StartupGraceSeconds: 120, PollSeconds: 60},
	}}
	ref := model.SessionRef{Agent: "pi", SourceID: "eval-review", SourcePath: "/tmp/eval-review.jsonl"}
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ps := &PreparedSession{Messages: []PreparedMessage{
		{ID: "u1", Role: "user", RedactedText: "one"},
		{ID: "u2", Role: "user", RedactedText: "two"},
		{ID: "u3", Role: "user", RedactedText: "three"},
	}}
	prev, _ := a.evaluateActivity(nil, ref, ps, "demo", t0)
	psLost := &PreparedSession{Messages: []PreparedMessage{
		{ID: "u1", Role: "user", RedactedText: "one"},
		{ID: "u3", Role: "user", RedactedText: "three"},
		{ID: "u4", Role: "user", RedactedText: "four"},
	}}
	prev, dec := a.evaluateActivity(prev, ref, psLost, "demo", t0.Add(5*time.Minute))
	if !dec.NeedsReview || !prev.NeedsReview || prev.State != store.ActivityObserving || !strings.Contains(dec.Reason, "confirm close") {
		t.Fatalf("lost message activity=%+v dec=%+v", prev, dec)
	}
	// A later new message must not clear a pending review.
	psMore := &PreparedSession{Messages: append(append([]PreparedMessage(nil), psLost.Messages...),
		PreparedMessage{ID: "u5", Role: "user", RedactedText: "five"})}
	prev, dec = a.evaluateActivity(prev, ref, psMore, "demo", t0.Add(10*time.Minute))
	if !prev.NeedsReview || dec.Ready || prev.State != store.ActivityObserving {
		t.Fatalf("review after new message activity=%+v dec=%+v", prev, dec)
	}

	// A missing message identity (empty IDs) must not panic or be treated as
	// message loss by count alone when prev has no recorded IDs.
	psNoIDs := &PreparedSession{Messages: []PreparedMessage{
		{ID: "", Role: "user", RedactedText: "one"},
		{ID: "", Role: "assistant", RedactedText: "two"},
	}}
	noIDApp := &App{Cfg: a.Cfg}
	prevNoID, dec := noIDApp.evaluateActivity(nil, ref, psNoIDs, "demo", t0)
	if prevNoID.NeedsReview || dec.Ready || prevNoID.State != store.ActivityActive {
		t.Fatalf("no-id initial activity=%+v dec=%+v", prevNoID, dec)
	}
	prevNoID, dec = noIDApp.evaluateActivity(prevNoID, ref, &PreparedSession{Messages: psNoIDs.Messages[:1]}, "demo", t0.Add(5*time.Minute))
	if !prevNoID.NeedsReview || dec.Ready {
		t.Fatalf("no-id truncated activity=%+v dec=%+v", prevNoID, dec)
	}
}

func TestActivityCommandsResolvePostInitSource(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()
	created := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	// Created after init, so this source has no row in the baseline state DB.
	writePiSession(t, e.piRoot, "2026-new-closed.jsonl", "pi-new-closed", e.projectDir, created, activityTestMessages(created), nil)
	a.Now = func() time.Time { return created.Add(time.Minute) }
	if _, err := a.Store.GetSessionBySource("pi", "pi-new-closed"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no row before command: %v", err)
	}
	confirm, err := a.ConfirmSessionClosed("pi-new-closed", "new source finished", "tester")
	if err != nil {
		t.Fatalf("ConfirmSessionClosed: %v", err)
	}
	if confirm.SessionID != 0 || confirm.State != store.ActivityClosed || confirm.Agent != "pi" {
		t.Fatalf("confirm=%+v want session_id 0", confirm)
	}
	res := runScheduledScanAt(t, a, created.Add(2*time.Minute))
	if res.Archived != 1 {
		t.Fatalf("closed post-init scan res=%+v", res)
	}
	sess, err := a.Store.GetSessionBySource("pi", "pi-new-closed")
	if err != nil || sess.Status != store.StatusArchived {
		t.Fatalf("closed post-init sess=%+v err=%v", sess, err)
	}
}

func countRawMarkdown(t *testing.T, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			n++
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return n
}
