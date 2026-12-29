package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

func gitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out := gitTestRaw(t, dir, args...)
	return strings.TrimSpace(string(out))
}

func gitTestRaw(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out.String())
	}
	return out.Bytes()
}

func initGitVault(t *testing.T, e *regressionEnv) string {
	t.Helper()
	remote := filepath.Join(e.tmp, "remote.git")
	cmd := exec.Command("git", "init", "--bare", "--initial-branch=main", remote)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v: %s", err, out)
	}
	gitTest(t, e.vault, "init", "--initial-branch=main")
	gitTest(t, e.vault, "config", "user.name", "Test User")
	gitTest(t, e.vault, "config", "user.email", "test@example.com")
	if _, err := os.Stat(filepath.Join(e.vault, "README.md")); os.IsNotExist(err) {
		if err := os.WriteFile(filepath.Join(e.vault, "README.md"), []byte("seed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitTest(t, e.vault, "remote", "add", "origin", remote)
	gitTest(t, e.vault, "add", "-A")
	gitTest(t, e.vault, "commit", "-m", "seed")
	gitTest(t, e.vault, "push", "-u", "origin", "main")
	return remote
}

func peerClone(t *testing.T, remote, dest string) {
	t.Helper()
	cmd := exec.Command("git", "clone", remote, dest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	gitTest(t, dest, "config", "user.name", "Peer")
	gitTest(t, dest, "config", "user.email", "peer@example.com")
}

func writeChatResponse(t *testing.T, w http.ResponseWriter, content string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	b, err := json.Marshal(map[string]any{
		"choices": []map[string]any{{
			"message": map[string]any{"content": content},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(b)
}

func suggestionsJSON(t *testing.T, suggestions []map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"suggestions": suggestions})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func configureEnhancement(a *App, baseURL string) {
	a.Cfg.Enhancement = config.EnhancementConfig{
		Enabled:           true,
		ConsentGeneration: 1,
		Provider:          "openai-compatible",
		BaseURL:           baseURL + "/v1",
		Model:             "test-model",
		APIKey:            "test-key",
		TimeoutSeconds:    5,
		DailyBudget:       2,
		InputRuneLimit:    8000,
	}
	a.Now = func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }
}

func installJSONVocab(t *testing.T, a *App, mutate func(*knowledge.Vocab)) string {
	t.Helper()
	v := *a.Vocab
	v.Concepts = append([]knowledge.Concept(nil), a.Vocab.Concepts...)
	v.Relations = append([]knowledge.Relation(nil), a.Vocab.Relations...)
	if mutate != nil {
		mutate(&v)
	}
	if v.Version == a.Vocab.Version {
		v.Version = a.Vocab.Version + 1
	}
	if err := v.Validate(); err != nil {
		t.Fatalf("test vocab invalid: %v", err)
	}
	path := filepath.Join(filepath.Dir(a.Cfg.Path), "vocab-approved.json")
	b, err := json.MarshalIndent(&v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, raw, _, err := knowledge.Load(path)
	if err != nil {
		t.Fatalf("load json vocab: %v", err)
	}
	a.Cfg.VocabPath = path
	a.Vocab = loaded
	a.VocabRaw = raw
	return path
}

func TestP1CAutoPublishAndRebase(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-auto.jsonl", "p1c-auto", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	remote := initGitVault(t, e)
	a.Cfg.Git.AutoPublish = true
	a.Cfg.Git.RetryLimit = 3
	a.Cfg.Git.RetryBackoffSeconds = 1
	res, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Archived != 1 || res.AutoPublish == nil || !res.AutoPublish.Pushed || res.AutoPublish.Status != "pushed" {
		t.Fatalf("initial auto publish: res=%+v err=%v issues=%+v", res, err, res.Issues)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1c-auto")
	if err != nil {
		t.Fatal(err)
	}
	rawPath := sess.RawPath
	firstRemote := gitTest(t, remote, "rev-parse", "main")
	if firstRemote != gitTest(t, e.vault, "rev-parse", "HEAD") {
		t.Fatalf("remote not pushed: remote=%s local=%s", firstRemote, gitTest(t, e.vault, "rev-parse", "HEAD"))
	}
	if files := gitTest(t, remote, "ls-tree", "-r", "--name-only", "main"); !strings.Contains(files, rawPath) {
		t.Fatalf("remote does not contain %s:\n%s", rawPath, files)
	}

	// A concurrent peer pushes an unrelated file while this device is offline.
	peer := filepath.Join(e.tmp, "peer")
	peerClone(t, remote, peer)
	if err := os.WriteFile(filepath.Join(peer, "peer-note.md"), []byte("from peer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, peer, "add", "peer-note.md")
	gitTest(t, peer, "commit", "-m", "peer update")
	gitTest(t, peer, "push", "origin", "main")
	peerHead := gitTest(t, remote, "rev-parse", "main")

	writePiSession(t, e.piRoot, "2026-p1c-auto.jsonl", "p1c-auto", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Fourth local update about Go", at: created.Add(4 * time.Second)},
	}, nil)
	res2, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan update: %v", err)
	}
	if res2.AutoPublish == nil || !res2.AutoPublish.Pushed {
		t.Fatalf("rebase auto publish failed: res=%+v issues=%+v", res2.AutoPublish, res2.Issues)
	}
	if !res2.AutoPublish.Rebased {
		t.Fatalf("expected auto rebase, result=%+v", res2.AutoPublish)
	}
	if files := gitTest(t, remote, "ls-tree", "-r", "--name-only", "main"); !strings.Contains(files, "peer-note.md") || !strings.Contains(files, rawPath) {
		t.Fatalf("remote loss after rebase:\n%s", files)
	}
	if got := string(gitTestRaw(t, remote, "show", "main:"+rawPath)); !strings.Contains(got, "Fourth local update about Go") {
		t.Fatalf("remote note not updated:\n%s", got)
	}
	if got := gitTest(t, remote, "rev-parse", "main"); got == firstRemote || got == peerHead {
		t.Fatalf("remote head did not advance: %s", got)
	}
}

func TestP1CRemoteOwnershipTamperBlocksPush(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-tamper.jsonl", "p1c-tamper", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	remote := initGitVault(t, e)
	a.Cfg.Git.AutoPublish = true
	a.Cfg.Git.RetryLimit = 2
	a.Cfg.Git.RetryBackoffSeconds = 1
	if res, err := a.Scan(false); err != nil || res.AutoPublish == nil || !res.AutoPublish.Pushed {
		t.Fatalf("initial scan res=%+v err=%v", res, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1c-tamper")
	if err != nil {
		t.Fatal(err)
	}
	rawPath := sess.RawPath

	// A compromised/misconfigured peer copies the managed note to a second
	// path. Its management block claims the original RawPath, so validation
	// must reject the whole remote state before any push.
	peer := filepath.Join(e.tmp, "peer")
	peerClone(t, remote, peer)
	srcNote := filepath.Join(peer, filepath.FromSlash(rawPath))
	noteBytes, err := os.ReadFile(srcNote)
	if err != nil {
		t.Fatal(err)
	}
	dupPath := filepath.Join(peer, filepath.FromSlash("raw-sessions/2026/2026-12-28-p1c-tamper.md"))
	if err := os.MkdirAll(filepath.Dir(dupPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dupPath, noteBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, peer, "add", "-A")
	gitTest(t, peer, "commit", "-m", "duplicate managed note")
	gitTest(t, peer, "push", "origin", "main")
	badRemote := gitTest(t, remote, "rev-parse", "main")

	// Local source changes and attempts an auto-publish on top of the bad remote.
	writePiSession(t, e.piRoot, "2026-p1c-tamper.jsonl", "p1c-tamper", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Local change after tamper", at: created.Add(4 * time.Second)},
	}, nil)
	res, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.AutoPublish == nil || res.AutoPublish.Status != "failed" {
		t.Fatalf("expected failed auto publish, res=%+v", res)
	}
	if !strings.Contains(res.AutoPublish.Message, "ownership validation") {
		t.Fatalf("unexpected failure message: %s", res.AutoPublish.Message)
	}
	if got := gitTest(t, remote, "rev-parse", "main"); got != badRemote {
		t.Fatalf("remote was modified despite tamper: got %s want %s", got, badRemote)
	}
}

func TestP1CPendingTransactionRecoversWithoutDuplicateCommit(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-recover.jsonl", "p1c-recover", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	_ = initGitVault(t, e)
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1c-recover")
	if err != nil {
		t.Fatal(err)
	}
	first, err := a.Sync(context.Background(), "initial publish")
	if err != nil || !first.Pushed {
		t.Fatalf("first sync res=%+v err=%v", first, err)
	}
	head := gitTest(t, e.vault, "rev-parse", "HEAD")
	txnID, err := a.Store.InsertGitTxn("manual_sync", "pending", []string{sess.RawPath}, "simulated crash after push", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.UpdateGitTxn(txnID, "pending", head, ""); err != nil {
		t.Fatal(err)
	}
	second, err := a.Sync(context.Background(), "retry after crash")
	if err != nil {
		t.Fatalf("recovery sync: %v", err)
	}
	if second.Status != "up_to_date" || !second.Pushed || second.TxnID != txnID || second.Committed || second.Commit != head {
		t.Fatalf("recovery result=%+v", second)
	}
	if got := gitTest(t, e.vault, "rev-parse", "HEAD"); got != head {
		t.Fatalf("duplicate commit created: before=%s after=%s", head, got)
	}
	last, err := a.Store.LatestGitTxn()
	if err != nil {
		t.Fatal(err)
	}
	if last.ID != txnID || last.Status != "synced" || last.CommitID != head {
		t.Fatalf("pending transaction not reconciled: %+v", last)
	}
}

func TestP1DEnhancementNewConceptApprovalAndEvidenceValidation(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1d-new.jsonl", "p1d-new", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "We started using Redis for caching today.", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Redis keeps our cache warm.", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Git stores version history safely on Linux.", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Example only:\n```sh\nKafka broker\n```\nNo real deployment.", at: created.Add(4 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	response := suggestionsJSON(t, []map[string]any{
		{"concept_id": "redis", "name": "Redis", "category": "technology", "evidence": []string{"u1", "u2"}, "confidence": 0.95},
		{"concept_id": "git", "evidence": []string{"u3"}, "confidence": 0.9},
		{"concept_id": "sqlite", "evidence": []string{"u3"}, "confidence": 0.9},
		{"concept_id": "postgres", "name": "Postgres", "category": "technology", "evidence": []string{"u1"}, "confidence": 0.9},
		{"concept_id": "kafka", "name": "Kafka", "category": "technology", "evidence": []string{"u4"}, "confidence": 0.9},
		{"concept_id": "evil", "name": "Evil", "category": "technology", "target": "../../evil.md", "evidence": []string{"u1"}, "confidence": 0.9},
		{"concept_id": "go", "relation_id": "unknown-relation", "target": "linux", "evidence": []string{"u3"}, "confidence": 0.9},
	})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeChatResponse(t, w, response)
	}))
	defer srv.Close()
	configureEnhancement(a, srv.URL)
	a.Cfg.Enhancement.AutoAdopt = true
	a.Cfg.Enhancement.AutoAdoptWhitelist = []string{"git", "redis", "evil"}
	res, err := a.EnhanceSession(context.Background(), "pi", "p1d-new")
	if err != nil {
		t.Fatalf("EnhanceSession: %v", err)
	}
	if !res.ModelCall || res.CacheHit || calls.Load() != 1 {
		t.Fatalf("unexpected model call state: %+v calls=%d", res, calls.Load())
	}
	if res.AutoApproved != 1 {
		t.Fatalf("auto approved=%d, want only existing git; result=%+v", res.AutoApproved, res)
	}
	byKey := map[string]store.ModelSuggestion{}
	for _, s := range res.Suggestions {
		byKey[s.ConceptID+"\x00"+s.RelationID] = s
	}
	if g, ok := byKey["git\x00"]; !ok || g.Status != "approved" || g.Reason != "auto_adopt_whitelist" {
		t.Fatalf("git suggestion=%+v ok=%v", g, ok)
	}
	if rd, ok := byKey["redis\x00"]; !ok || rd.Status != "pending" || rd.Name != "Redis" || rd.Category != "technology" || !strings.Contains(rd.Target, "04-Technologies/Redis") {
		t.Fatalf("redis new concept must stay pending despite whitelist: %+v ok=%v", rd, ok)
	}
	if _, ok := byKey["sqlite\x00"]; ok {
		t.Fatalf("fake evidence for existing concept was accepted: %+v", byKey["sqlite\x00"])
	}
	if _, ok := byKey["postgres\x00"]; ok {
		t.Fatalf("unrelated new concept evidence was accepted")
	}
	if _, ok := byKey["kafka\x00"]; ok {
		t.Fatalf("fenced-code-only concept was accepted")
	}
	if _, ok := byKey["evil\x00"]; ok {
		t.Fatalf("path traversal new concept was accepted")
	}
	reasonContains := func(conceptID, want string) bool {
		for _, r := range res.Rejected {
			if r.ConceptID == conceptID && strings.Contains(r.Reason, want) {
				return true
			}
		}
		return false
	}
	if !reasonContains("sqlite", "does not mention") {
		t.Fatalf("missing sqlite rejection reason: %+v", res.Rejected)
	}
	if !reasonContains("postgres", "does not independently mention") || !reasonContains("kafka", "does not independently mention") {
		t.Fatalf("missing new-concept evidence rejection: %+v", res.Rejected)
	}
	if !reasonContains("evil", "failed local validation") {
		t.Fatalf("missing invalid target rejection: %+v", res.Rejected)
	}
	if !reasonContains("go", "relation is not in the approved vocabulary") {
		t.Fatalf("missing unknown relation rejection: %+v", res.Rejected)
	}

	installJSONVocab(t, a, nil)
	beforeVersion := a.Vocab.Version
	sess, err := a.Store.GetSessionBySource("pi", "p1d-new")
	if err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	if err := a.DecideEnhancement("pi", "p1d-new", "redis", "", "approved", "user approved"); err != nil {
		t.Fatalf("approve new concept: %v", err)
	}
	if a.Vocab.Version != beforeVersion+1 {
		t.Fatalf("vocab version=%d want %d", a.Vocab.Version, beforeVersion+1)
	}
	if _, ok := conceptByID(a.Vocab, "redis"); !ok {
		t.Fatalf("approved concept redis not found in vocabulary")
	}
	noteBytes, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(noteBytes), "04-Technologies/Redis") {
		t.Fatalf("note not re-rendered with new concept:\n%s", noteBytes)
	}
	vocabBytes, err := os.ReadFile(a.Cfg.VocabPath)
	if err != nil {
		t.Fatal(err)
	}
	var storedVocab knowledge.Vocab
	if err := json.Unmarshal(vocabBytes, &storedVocab); err != nil {
		t.Fatalf("approved JSON vocabulary is invalid: %v", err)
	}
	if _, ok := conceptByID(&storedVocab, "redis"); !ok {
		t.Fatalf("redis missing from persisted JSON vocabulary")
	}
	// Repeat approval must be idempotent and must not bump the vocabulary again.
	if err := a.DecideEnhancement("pi", "p1d-new", "redis", "", "approved", "again"); err != nil {
		t.Fatalf("repeat approval: %v", err)
	}
	if a.Vocab.Version != beforeVersion+1 {
		t.Fatalf("repeat approval bumped vocabulary version to %d", a.Vocab.Version)
	}
}

func TestP1DEnhancementCacheBudgetAndGitRetryDoesNotCallModel(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1d-cache.jsonl", "p1d-cache", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "Go makes service binaries simple.", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "We test the Go service on Linux.", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Second Go question about tracing.", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	_ = initGitVault(t, e)
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	var calls atomic.Int32
	response := suggestionsJSON(t, []map[string]any{
		{"concept_id": "go", "evidence": []string{"u1", "u2"}, "confidence": 0.9},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeChatResponse(t, w, response)
	}))
	defer srv.Close()
	configureEnhancement(a, srv.URL)
	ctx := context.Background()
	first, err := a.EnhanceSession(ctx, "pi", "p1d-cache")
	if err != nil || !first.ModelCall || first.CacheHit {
		t.Fatalf("first enhance res=%+v err=%v", first, err)
	}
	second, err := a.EnhanceSession(ctx, "pi", "p1d-cache")
	if err != nil || second.ModelCall || !second.CacheHit {
		t.Fatalf("second enhance should hit cache: res=%+v err=%v", second, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("cache hit called model: calls=%d", calls.Load())
	}
	// Vocab version/hash change invalidates the cache key.
	installJSONVocab(t, a, func(v *knowledge.Vocab) {
		for i := range v.Concepts {
			if v.Concepts[i].ID == "go" {
				v.Concepts[i].Aliases = append(v.Concepts[i].Aliases, "golang")
			}
		}
	})
	third, err := a.EnhanceSession(ctx, "pi", "p1d-cache")
	if err != nil || !third.ModelCall || third.CacheHit || calls.Load() != 2 {
		t.Fatalf("vocab change should miss cache: res=%+v err=%v calls=%d", third, err, calls.Load())
	}
	// Another key-changing config (input limit) must be rejected by budget=2.
	a.Cfg.Enhancement.InputRuneLimit = 4000
	if _, err := a.EnhanceSession(ctx, "pi", "p1d-cache"); !errors.Is(err, store.ErrBudgetExhausted) {
		t.Fatalf("expected budget exhaustion, got %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("budget exhaustion still called model: calls=%d", calls.Load())
	}

	// Git auto-publish conflict/retry must not consume any model call budget.
	device := a.deviceID()
	day := "2026-12-28"
	usedBefore, err := a.Store.ModelCallsUsed(device, day)
	if err != nil || usedBefore != 2 {
		t.Fatalf("model calls used=%d err=%v", usedBefore, err)
	}
	a.Cfg.Git.AutoPublish = true
	a.Cfg.Git.RetryLimit = 3
	a.Cfg.Git.RetryBackoffSeconds = 1
	res, err := a.Scan(false)
	if err != nil || res.AutoPublish == nil || !res.AutoPublish.Pushed {
		t.Fatalf("auto publish scan res=%+v err=%v", res, err)
	}
	// Simulate a peer push after the first publish, then force a second sync
	// through the normal pull/reconcile path.
	remote := gitTest(t, e.vault, "remote", "get-url", "origin")
	peer := filepath.Join(e.tmp, "cache-peer")
	peerClone(t, remote, peer)
	if err := os.WriteFile(filepath.Join(peer, "peer-cache.md"), []byte("peer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, peer, "add", "peer-cache.md")
	gitTest(t, peer, "commit", "-m", "peer push")
	gitTest(t, peer, "push", "origin", "main")
	writePiSession(t, e.piRoot, "2026-p1d-cache.jsonl", "p1d-cache", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "Go makes service binaries simple.", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "We test the Go service on Linux.", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Second Go question about tracing.", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Third Go question after peer push.", at: created.Add(4 * time.Second)},
	}, nil)
	res2, err := a.Scan(false)
	if err != nil || res2.AutoPublish == nil || !res2.AutoPublish.Pushed || !res2.AutoPublish.Rebased {
		t.Fatalf("git retry scan res=%+v err=%v", res2.AutoPublish, err)
	}
	usedAfter, err := a.Store.ModelCallsUsed(device, day)
	if err != nil || usedAfter != usedBefore || calls.Load() != 2 {
		t.Fatalf("git retry consumed model calls: before=%d after=%d mock=%d err=%v", usedBefore, usedAfter, calls.Load(), err)
	}
}

func TestP1DEnhancementTimeoutAndRestartDoNotRetry(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1d-timeout.jsonl", "p1d-timeout", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "Go timeout question one", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Go timeout question two", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Go timeout question three", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		a.Close()
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	var calls atomic.Int32
	response := suggestionsJSON(t, []map[string]any{{"concept_id": "go", "evidence": []string{"u1"}, "confidence": 0.9}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(1500 * time.Millisecond)
		writeChatResponse(t, w, response)
	}))
	defer srv.Close()
	configureEnhancement(a, srv.URL)
	a.Cfg.Enhancement.TimeoutSeconds = 1
	if err := a.Cfg.Save(); err != nil {
		a.Close()
		t.Fatalf("save config: %v", err)
	}
	start := time.Now()
	if _, err := a.EnhanceSession(context.Background(), "pi", "p1d-timeout"); err == nil {
		a.Close()
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 1400*time.Millisecond {
		a.Close()
		t.Fatalf("timeout took too long: %v", time.Since(start))
	}
	if _, err := a.EnhanceSession(context.Background(), "pi", "p1d-timeout"); !errors.Is(err, store.ErrCallAlreadyMade) {
		a.Close()
		t.Fatalf("same request after timeout must not retry: %v", err)
	}
	if calls.Load() != 1 {
		a.Close()
		t.Fatalf("timeout retried model: calls=%d", calls.Load())
	}
	device := a.deviceID()
	used, err := a.Store.ModelCallsUsed(device, "2026-12-28")
	if err != nil || used != 1 {
		a.Close()
		t.Fatalf("used=%d err=%v", used, err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	b, err := Open(e.configPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer b.Close()
	b.Now = func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }
	if _, err := b.EnhanceSession(context.Background(), "pi", "p1d-timeout"); !errors.Is(err, store.ErrCallAlreadyMade) {
		t.Fatalf("restart must not retry timed-out request: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("restart retried model: calls=%d", calls.Load())
	}
}

func TestP1DEnhancementRevocationAndLateDecisionDiscard(t *testing.T) {
	cases := []struct {
		name string
		hook func(a *App, sess *store.Session)
	}{
		{
			name: "consent revoked during request",
			hook: func(a *App, sess *store.Session) {
				a.Cfg.Enhancement.Enabled = false
			},
		},
		{
			name: "manual exclude added during request",
			hook: func(a *App, sess *store.Session) {
				if err := a.Store.SetConceptDecision(sess.ID, "go", "exclude", "manual exclude"); err != nil {
					panic(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := setupRegressionEnv(t)
			created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
			writePiSession(t, e.piRoot, "2026-p1d-revoke.jsonl", "p1d-revoke", e.projectDir, created, []piMsg{
				{id: "u1", role: "user", text: "Go question one", at: created.Add(time.Second)},
				{id: "u2", role: "user", text: "Go question two", at: created.Add(2 * time.Second)},
				{id: "u3", role: "user", text: "Go question three", at: created.Add(3 * time.Second)},
			}, nil)
			a := e.initApp(t)
			defer a.Close()
			if res, err := a.Scan(false); err != nil || res.Archived != 1 {
				t.Fatalf("Scan res=%+v err=%v", res, err)
			}
			sess, err := a.Store.GetSessionBySource("pi", "p1d-revoke")
			if err != nil {
				t.Fatal(err)
			}
			notePath := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
			before, err := os.ReadFile(notePath)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			response := suggestionsJSON(t, []map[string]any{{"concept_id": "go", "evidence": []string{"u1"}, "confidence": 0.9}})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				tc.hook(a, sess)
				writeChatResponse(t, w, response)
			}))
			defer srv.Close()
			configureEnhancement(a, srv.URL)
			if _, err := a.EnhanceSession(context.Background(), "pi", "p1d-revoke"); err == nil {
				t.Fatal("expected late response to be discarded")
			}
			suggestions, err := a.Store.ListModelSuggestions("pi", "p1d-revoke")
			if err != nil {
				t.Fatal(err)
			}
			if len(suggestions) != 0 {
				t.Fatalf("late response wrote suggestions: %+v", suggestions)
			}
			after, err := os.ReadFile(notePath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("late response modified the note")
			}
			used, err := a.Store.ModelCallsUsed(a.deviceID(), "2026-12-28")
			if err != nil || used != 1 || calls.Load() != 1 {
				t.Fatalf("call accounting wrong: used=%d calls=%d err=%v", used, calls.Load(), err)
			}
			if tc.name == "consent revoked during request" {
				a.Cfg.Enhancement.Enabled = true
				if _, err := a.EnhanceSession(context.Background(), "pi", "p1d-revoke"); !errors.Is(err, store.ErrCallAlreadyMade) {
					t.Fatalf("discarded response must not be cached: %v", err)
				}
				if calls.Load() != 1 {
					t.Fatalf("discarded response triggered second call: %d", calls.Load())
				}
			}
		})
	}
}

func TestP1DVocabRelationBackfillPreviewConfirmIdempotentAndResume(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1d-backfill-a.jsonl", "p1d-bf-a", e.projectDir, created, []piMsg{
		{id: "a1", role: "user", text: "Git on Linux tracks all changes.", at: created.Add(time.Second)},
		{id: "a2", role: "user", text: "Docker runs containers on Linux.", at: created.Add(2 * time.Second)},
		{id: "a3", role: "user", text: "SQLite stores local state.", at: created.Add(3 * time.Second)},
	}, nil)
	writePiSession(t, e.piRoot, "2026-p1d-backfill-b.jsonl", "p1d-bf-b", e.projectDir, created.Add(time.Hour), []piMsg{
		{id: "b1", role: "user", text: "Go services run on Linux.", at: created.Add(time.Hour + time.Second)},
		{id: "b2", role: "user", text: "Git and Docker help Go delivery.", at: created.Add(time.Hour + 2*time.Second)},
		{id: "b3", role: "user", text: "SQLite stores Go test fixtures.", at: created.Add(time.Hour + 3*time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 2 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	installJSONVocab(t, a, func(v *knowledge.Vocab) {
		v.Relations = append(v.Relations, knowledge.Relation{
			ID:               "runs-on",
			Name:             "runs on",
			SourceType:       "technology",
			TargetType:       "technology",
			Cardinality:      "many",
			EvidenceRequired: true,
			Projection:       "runs_on",
		})
	})
	ctx := context.Background()
	sessA, err := a.Store.GetSessionBySource("pi", "p1d-bf-a")
	if err != nil {
		t.Fatal(err)
	}
	sessB, err := a.Store.GetSessionBySource("pi", "p1d-bf-b")
	if err != nil {
		t.Fatal(err)
	}
	noteA := filepath.Join(e.vault, filepath.FromSlash(sessA.RawPath))
	noteB := filepath.Join(e.vault, filepath.FromSlash(sessB.RawPath))
	beforeA, err := os.ReadFile(noteA)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := a.Backfill(ctx, BackfillOptions{Preview: true})
	if err != nil {
		t.Fatalf("Backfill preview: %v", err)
	}
	if preview.Status != "preview" || preview.Changed != 2 || preview.Processed != 2 || preview.RunID != 0 {
		t.Fatalf("preview result=%+v", preview)
	}
	afterPreview, err := os.ReadFile(noteA)
	if err != nil || !bytes.Equal(beforeA, afterPreview) {
		t.Fatalf("preview modified note: err=%v", err)
	}
	// Process session A first so that only session B remains for a simulated
	// interrupted run.
	firstScope, err := a.Backfill(ctx, BackfillOptions{Confirm: true, Scope: strconv.FormatInt(sessA.ID, 10)})
	if err != nil || firstScope.Status != "completed" || firstScope.Changed != 1 {
		t.Fatalf("scoped backfill res=%+v err=%v", firstScope, err)
	}
	beforeB, err := os.ReadFile(noteB)
	if err != nil {
		t.Fatal(err)
	}
	interruptedID, err := a.Store.CreateBackfillRun(a.Vocab.Version, a.vocabHash(), "all")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.UpdateBackfillRun(interruptedID, "failed", sessA.ID, 1, 1, 0); err != nil {
		t.Fatal(err)
	}
	resumed, err := a.Backfill(ctx, BackfillOptions{Confirm: true})
	if err != nil {
		t.Fatalf("resumed backfill: %v", err)
	}
	if resumed.RunID != interruptedID || resumed.Status != "completed" || resumed.Processed != 2 || resumed.Changed != 2 {
		t.Fatalf("resume result=%+v", resumed)
	}
	if len(resumed.ChangedIDs) != 1 || resumed.ChangedIDs[0] != sessB.ID {
		t.Fatalf("resume reprocessed completed sessions: changed ids=%v want [%d]", resumed.ChangedIDs, sessB.ID)
	}
	afterB, err := os.ReadFile(noteB)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(beforeB, afterB) {
		t.Fatalf("resumed backfill did not update session B note")
	}
	if !strings.Contains(string(afterB), "runs_on:") {
		t.Fatalf("relation projection missing from backfilled note:\n%s", afterB)
	}
	// Idempotent confirmed run (new completed run) and preview report no changes.
	again, err := a.Backfill(ctx, BackfillOptions{Confirm: true})
	if err != nil || again.Status != "completed" || again.Changed != 0 || again.Processed != 2 {
		t.Fatalf("idempotent backfill res=%+v err=%v", again, err)
	}
	preview2, err := a.Backfill(ctx, BackfillOptions{Preview: true})
	if err != nil || preview2.Changed != 0 || preview2.Processed != 2 {
		t.Fatalf("idempotent preview res=%+v err=%v", preview2, err)
	}
}

func TestP1DConcurrentBudgetIsTwo(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	for i, name := range []string{"one", "two", "three"} {
		writePiSession(t, e.piRoot, "2026-p1d-budget-"+name+".jsonl", "p1d-budget-"+name, e.projectDir, created.Add(time.Duration(i)*time.Hour), []piMsg{
			{id: "u1", role: "user", text: "Go budget question " + name + " first", at: created.Add(time.Duration(i)*time.Hour + time.Second)},
			{id: "u2", role: "user", text: "Go budget question " + name + " second", at: created.Add(time.Duration(i)*time.Hour + 2*time.Second)},
			{id: "u3", role: "user", text: "Go budget question " + name + " third", at: created.Add(time.Duration(i)*time.Hour + 3*time.Second)},
		}, nil)
	}
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 3 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	var calls atomic.Int32
	response := suggestionsJSON(t, []map[string]any{{"concept_id": "go", "evidence": []string{"u1"}, "confidence": 0.9}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(40 * time.Millisecond)
		writeChatResponse(t, w, response)
	}))
	defer srv.Close()
	configureEnhancement(a, srv.URL)

	sources := []string{"p1d-budget-one", "p1d-budget-two", "p1d-budget-three"}
	start := make(chan struct{})
	errs := make(chan error, len(sources))
	var wg sync.WaitGroup
	for _, sourceID := range sources {
		sourceID := sourceID
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := a.EnhanceSession(context.Background(), "pi", sourceID)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	var okCount, budgetErrCount int
	for err := range errs {
		switch {
		case err == nil:
			okCount++
		case errors.Is(err, store.ErrBudgetExhausted):
			budgetErrCount++
		default:
			t.Fatalf("unexpected enhance error: %v", err)
		}
	}
	if okCount != 2 || budgetErrCount != 1 || calls.Load() != 2 {
		t.Fatalf("concurrent budget results: ok=%d budget=%d calls=%d", okCount, budgetErrCount, calls.Load())
	}
	used, err := a.Store.ModelCallsUsed(a.deviceID(), "2026-12-28")
	if err != nil || used != 2 {
		t.Fatalf("model call accounting used=%d err=%v", used, err)
	}
}

func TestP1DVocabAlternationBackfillAndStaleApproval(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1d-alt.jsonl", "p1d-alt", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "We use Redis with Go on Linux.", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Redis issues were fixed in Go.", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Go tests run on Linux.", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1d-alt")
	if err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(e.vault, filepath.FromSlash(sess.RawPath))
	// Vocab v2 adds a relation; backfill writes the projection.
	installJSONVocab(t, a, func(v *knowledge.Vocab) {
		v.Relations = append(v.Relations, knowledge.Relation{
			ID: "runs-on", Name: "runs on", SourceType: "technology", TargetType: "technology",
			Cardinality: "many", EvidenceRequired: true, Projection: "runs_on",
		})
	})
	if res, err := a.Backfill(context.Background(), BackfillOptions{Confirm: true}); err != nil || res.Changed != 1 {
		t.Fatalf("v2 backfill res=%+v err=%v", res, err)
	}
	b, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "runs_on:") {
		t.Fatalf("v2 relation projection missing:\n%s", b)
	}
	// Vocab v3 removes the relation; backfill must remove the projection.
	installJSONVocab(t, a, func(v *knowledge.Vocab) {
		v.Relations = nil
	})
	if res, err := a.Backfill(context.Background(), BackfillOptions{Preview: true}); err != nil || res.Changed != 1 || res.Processed != 1 {
		t.Fatalf("v3 preview res=%+v err=%v", res, err)
	}
	if res, err := a.Backfill(context.Background(), BackfillOptions{Confirm: true}); err != nil || res.Changed != 1 {
		t.Fatalf("v3 backfill res=%+v err=%v", res, err)
	}
	b, err = os.ReadFile(notePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "runs_on:") {
		t.Fatalf("old relation projection remained after vocab removal:\n%s", b)
	}

	// Prepare a pending new-concept suggestion, then modify the vocab file
	// externally. Approval must refuse to overwrite the externally changed file.
	installJSONVocab(t, a, nil)
	if err := a.Store.UpsertModelSuggestion(&store.ModelSuggestion{
		Agent: "pi", SourceID: "p1d-alt", ConceptID: "redis", Name: "Redis", Category: "technology",
		Target: "04-Technologies/Redis.md", Evidence: []string{"u1", "u2"}, Confidence: 0.9, Status: "pending",
	}); err != nil {
		t.Fatal(err)
	}
	// Ensure the target matches the deterministic validated form.
	if cand, cerr := knowledge.NewCandidateConcept("redis", "Redis", "technology", "04-Technologies/Redis.md"); cerr == nil {
		if err := a.Store.UpsertModelSuggestion(&store.ModelSuggestion{
			Agent: "pi", SourceID: "p1d-alt", ConceptID: "redis", Name: cand.Name, Category: cand.Category,
			Target: cand.Target, Evidence: []string{"u1", "u2"}, Confidence: 0.9, Status: "pending",
		}); err != nil {
			t.Fatal(err)
		}
	}
	versionBefore := a.Vocab.Version
	path := a.Cfg.VocabPath
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, []byte("\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	err = a.DecideEnhancement("pi", "p1d-alt", "redis", "", "approved", "approve")
	if err == nil || !strings.Contains(err.Error(), "vocabulary file changed since load") {
		t.Fatalf("stale vocabulary approval error=%v", err)
	}
	if a.Vocab.Version != versionBefore {
		t.Fatalf("stale approval changed in-memory vocab version %d -> %d", versionBefore, a.Vocab.Version)
	}
}

func TestP1CRemoteDuplicateIdentityDifferentPathBlocksPush(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-dup.jsonl", "p1c-dup", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	remote := initGitVault(t, e)
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("Scan res=%+v err=%v", res, err)
	}
	first, err := a.Sync(context.Background(), "initial publish")
	if err != nil || !first.Pushed {
		t.Fatalf("initial sync res=%+v err=%v", first, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1c-dup")
	if err != nil {
		t.Fatal(err)
	}
	rawPath := sess.RawPath
	peer := filepath.Join(e.tmp, "peer-dup")
	peerClone(t, remote, peer)
	original, err := os.ReadFile(filepath.Join(peer, filepath.FromSlash(rawPath)))
	if err != nil {
		t.Fatal(err)
	}
	block, body, err := render.ParseManagementBlock(string(original))
	if err != nil {
		t.Fatalf("parse management block: %v", err)
	}
	altPath := "raw-sessions/other-device/duplicate-identity.md"
	block.RawPath = altPath
	encoded, err := render.EncodeManagementBlock(body, block)
	if err != nil {
		t.Fatalf("encode changed path block: %v", err)
	}
	altFull := filepath.Join(peer, filepath.FromSlash(altPath))
	if err := os.MkdirAll(filepath.Dir(altFull), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altFull, []byte(encoded), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, peer, "add", "-A")
	gitTest(t, peer, "commit", "-m", "duplicate session at a different path")
	gitTest(t, peer, "push", "origin", "main")
	badRemote := gitTest(t, remote, "rev-parse", "main")

	writePiSession(t, e.piRoot, "2026-p1c-dup.jsonl", "p1c-dup", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Local update after duplicate", at: created.Add(4 * time.Second)},
	}, nil)
	if res, err := a.Scan(false); err != nil || res.Updated != 1 {
		t.Fatalf("update Scan res=%+v err=%v", res, err)
	}
	res, err := a.Sync(context.Background(), "attempt publish")
	if err == nil {
		t.Fatalf("sync unexpectedly succeeded: %+v", res)
	}
	if !strings.Contains(err.Error(), "multiple remote paths") && !strings.Contains(err.Error(), "does not match remote path") && !strings.Contains(err.Error(), "exists locally at") {
		t.Fatalf("unexpected ownership error: %v", err)
	}
	if got := gitTest(t, remote, "rev-parse", "main"); got != badRemote {
		t.Fatalf("remote modified despite duplicate identity: %s -> %s", badRemote, got)
	}
}

func TestP1CTransferPublishRemoteOwnershipAndOldWriterBlocked(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 11, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-transfer.jsonl", "p1c-transfer", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	remote := initGitVault(t, e)
	a.Cfg.Git.RetryLimit = 2
	a.Cfg.Git.RetryBackoffSeconds = 1
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("scan res=%+v err=%v", res, err)
	}
	if seed, err := a.Sync(context.Background(), "seed"); err != nil || !seed.Pushed {
		t.Fatalf("seed sync res=%+v err=%v", seed, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1c-transfer")
	if err != nil {
		t.Fatal(err)
	}
	oldDevice, oldInstall := a.deviceID(), a.installID()
	tr, err := a.Transfer(TransferRequest{
		SessionKey: "p1c-transfer", ToDeviceID: "target-device", ToInstallID: "target-install",
		Reason: "handoff", Confirm: true,
	})
	if err != nil || !tr.Applied {
		t.Fatalf("transfer res=%+v err=%v", tr, err)
	}
	pushed, err := a.Sync(context.Background(), "publish transfer")
	if err != nil || !pushed.Pushed {
		t.Fatalf("publish transfer res=%+v err=%v", pushed, err)
	}
	remoteNote := string(gitTestRaw(t, remote, "show", "main:"+sess.RawPath))
	block, _, err := render.ParseManagementBlock(remoteNote)
	if err != nil {
		t.Fatal(err)
	}
	if block.OwnerDeviceID != "target-device" || block.OwnerInstallID != "target-install" || block.OwnerEpoch != 2 {
		t.Fatalf("remote ownership not updated: %+v", block)
	}

	// The designated target installation may pull a note whose epoch is ahead
	// of its stale local index when the remote owner matches this installation.
	cur, err := a.Store.GetSessionBySource("pi", "p1c-transfer")
	if err != nil {
		t.Fatal(err)
	}
	cur.OwnerDeviceID, cur.OwnerInstallID, cur.OwnerEpoch = oldDevice, oldInstall, 1
	if err := a.Store.UpdateSession(cur); err != nil {
		t.Fatal(err)
	}
	a.Cfg.DeviceID = "target-device"
	a.InstallID = "target-install"
	targetRes, err := a.Sync(context.Background(), "target pull")
	if err != nil {
		t.Fatalf("designated target pull should be allowed: %v", err)
	}
	if targetRes.Status != "up_to_date" || targetRes.Pushed {
		t.Fatalf("target sync should not create/push a new commit: %+v", targetRes)
	}

	// An old-index writer (or an old installation) must be rejected before any
	// push once it sees the newer remote ownership.
	headBefore := gitTest(t, remote, "rev-parse", "main")
	cur, err = a.Store.GetSessionBySource("pi", "p1c-transfer")
	if err != nil {
		t.Fatal(err)
	}
	cur.OwnerDeviceID, cur.OwnerInstallID, cur.OwnerEpoch = oldDevice, oldInstall, 1
	if err := a.Store.UpdateSession(cur); err != nil {
		t.Fatal(err)
	}
	a.Cfg.DeviceID, a.InstallID = oldDevice, oldInstall
	if res, err := a.Sync(context.Background(), "stale writer attempt"); err == nil {
		t.Fatalf("old writer sync should fail, got res=%+v", res)
	} else if !strings.Contains(err.Error(), "newer than local epoch") {
		t.Fatalf("unexpected stale-writer error: %v", err)
	}
	if got := gitTest(t, remote, "rev-parse", "main"); got != headBefore {
		t.Fatalf("remote changed despite rejected stale writer: %s != %s", got, headBefore)
	}
}

func TestP1DApprovedModelRelationRevalidatedAndRendered(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 10, 30, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1d-rel.jsonl", "p1d-rel", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "We adopted Go for the billing service.", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "The billing service runs on Linux hosts.", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "We do not use SQLite for billing storage.", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Example only: `Redis` and `SQLite` in inline code.", at: created.Add(4 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	if res, err := a.Scan(false); err != nil || res.Archived != 1 {
		t.Fatalf("scan res=%+v err=%v", res, err)
	}
	installJSONVocab(t, a, func(v *knowledge.Vocab) {
		v.Relations = append(v.Relations, knowledge.Relation{
			ID: "runs-on", Name: "运行于", SourceType: "technology", TargetType: "technology",
			Cardinality: "many", Projection: "runs_on",
		})
	})
	response := suggestionsJSON(t, []map[string]any{
		{"concept_id": "go", "relation_id": "runs-on", "target": "linux", "evidence": []string{"u1", "u2"}, "confidence": 0.99},
		{"concept_id": "go", "relation_id": "runs-on", "target": "linux", "evidence": []string{"u1", "u2", "u3"}, "confidence": 0.99},
		{"concept_id": "sqlite", "evidence": []string{"u3"}, "confidence": 0.99},
		{"concept_id": "redis", "name": "Redis", "category": "technology", "evidence": []string{"u4"}, "confidence": 0.99},
		{"concept_id": "git", "relation_id": "runs-on", "target": "linux", "evidence": []string{"u2"}, "confidence": 0.99},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeChatResponse(t, w, response)
	}))
	defer srv.Close()
	configureEnhancement(a, srv.URL)
	res, err := a.EnhanceSession(context.Background(), "pi", "p1d-rel")
	if err != nil {
		t.Fatalf("EnhanceSession: %v", err)
	}
	var rel *store.ModelSuggestion
	for i := range res.Suggestions {
		if res.Suggestions[i].RelationID == "runs-on" {
			rel = &res.Suggestions[i]
		}
	}
	if rel == nil || rel.Status != "pending" || len(res.Suggestions) != 1 {
		t.Fatalf("expected one pending relation suggestion, got %+v", res.Suggestions)
	}
	reasonContains := func(conceptID, want string) bool {
		for _, r := range res.Rejected {
			if r.ConceptID == conceptID && strings.Contains(r.Reason, want) {
				return true
			}
		}
		return false
	}
	if !reasonContains("sqlite", "does not mention") {
		t.Fatalf("negated SQLite evidence should be rejected: %+v", res.Rejected)
	}
	if !reasonContains("redis", "does not independently mention") {
		t.Fatalf("inline-code Redis evidence should be rejected: %+v", res.Rejected)
	}
	if !reasonContains("git", "does not cover both concepts") {
		t.Fatalf("relation evidence covering only Linux should be rejected: %+v", res.Rejected)
	}
	// Approval re-renders the managed note with the approved relation evidence.
	if err := a.DecideEnhancement("pi", "p1d-rel", "go", "runs-on", "approved", "test approval"); err != nil {
		t.Fatalf("DecideEnhancement: %v", err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1d-rel")
	if err != nil {
		t.Fatal(err)
	}
	note, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(sess.RawPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note), "runs_on:") || !strings.Contains(string(note), "[[04-Technologies/Linux]]") {
		t.Fatalf("approved relation missing from frontmatter:\n%s", note)
	}
	block, _, err := render.ParseManagementBlock(string(note))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range block.Relations {
		if r.RelationID == "runs-on" && r.SourceConcept == "go" && r.TargetConcept == "linux" {
			found = true
			if len(r.Evidence) != 2 || r.Evidence[0] != "u1" || r.Evidence[1] != "u2" {
				t.Fatalf("approved relation evidence = %v, want [u1 u2]", r.Evidence)
			}
		}
	}
	if !found {
		t.Fatalf("relation missing from management block: %+v", block.Relations)
	}
	// A later scan must preserve the approved relation deterministically.
	if _, err := a.Scan(false); err != nil {
		t.Fatal(err)
	}
	note2, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(sess.RawPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(note2), "runs_on:") || !strings.Contains(string(note2), "[[04-Technologies/Linux]]") {
		t.Fatalf("relation lost after rescan:\n%s", note2)
	}
	// Manual exclusion of either endpoint must suppress the relation even
	// though the model suggestion was previously approved.
	if _, err := a.OverrideConcept("p1d-rel", "linux", "exclude", "user excluded target"); err != nil {
		t.Fatalf("OverrideConcept exclude: %v", err)
	}
	note3, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(sess.RawPath)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(note3), "runs_on:") || strings.Contains(string(note3), "知识关系") {
		t.Fatalf("excluded concept relation still rendered:\n%s", note3)
	}
	block3, _, err := render.ParseManagementBlock(string(note3))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range block3.Relations {
		if r.RelationID == "runs-on" && (r.SourceConcept == "go" || r.TargetConcept == "linux") {
			t.Fatalf("excluded relation still present in management block: %+v", r)
		}
	}
}

func TestP1CScheduledScanRetriesPendingPublishWithoutNewSession(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 11, 30, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-retry.jsonl", "p1c-retry", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	remote := initGitVault(t, e)
	a.Cfg.Git.AutoPublish = true
	a.Cfg.Git.RetryLimit = 2
	a.Cfg.Git.RetryBackoffSeconds = 1
	if res, err := a.Scan(false); err != nil || res.AutoPublish == nil || !res.AutoPublish.Pushed {
		t.Fatalf("initial scan res=%+v err=%v", res, err)
	}
	sess, err := a.Store.GetSessionBySource("pi", "p1c-retry")
	if err != nil {
		t.Fatal(err)
	}
	// Add a local change, then take the remote offline so its auto-publish
	// leaves a durable pending transaction and local working-tree changes.
	writePiSession(t, e.piRoot, "2026-p1c-retry.jsonl", "p1c-retry", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Fourth offline change", at: created.Add(4 * time.Second)},
	}, nil)
	offline := remote + ".offline"
	if err := os.Rename(remote, offline); err != nil {
		t.Fatal(err)
	}
	failed, ferr := a.Scan(false)
	if ferr == nil && (failed.AutoPublish == nil || failed.AutoPublish.Status == "pushed" || failed.AutoPublish.Status == "up_to_date") {
		t.Fatalf("expected failed offline auto publish, res=%+v", failed.AutoPublish)
	}
	if failed.AutoPublish == nil || failed.AutoPublish.Message == "" {
		t.Fatalf("offline auto publish should report failure: %+v", failed)
	}
	if err := os.Rename(offline, remote); err != nil {
		t.Fatal(err)
	}
	// A scheduled scan with no new source changes must still reconcile and
	// publish the pending transaction (retry due even without a new session).
	before, err := a.Store.PendingGitTxns()
	if err != nil || len(before) == 0 {
		t.Fatalf("pending git txn missing after offline failure: txns=%+v err=%v", before, err)
	}
	retry, err := a.ScanWithOptions(false, ScanOptions{Scheduled: true})
	if err != nil {
		t.Fatalf("scheduled retry scan: %v", err)
	}
	if retry.AutoPublish == nil || !retry.AutoPublish.Pushed {
		t.Fatalf("scheduled scan did not publish pending txn: res=%+v issues=%+v", retry.AutoPublish, retry.Issues)
	}
	if retry.Updated != 0 || retry.Archived != 0 {
		t.Fatalf("scheduled retry should not need to re-archive: %+v", retry)
	}
	remoteHead := gitTest(t, remote, "rev-parse", "main")
	localHead := gitTest(t, e.vault, "rev-parse", "HEAD")
	if remoteHead != localHead {
		t.Fatalf("pending transaction not pushed: remote=%s local=%s", remoteHead, localHead)
	}
	remoteNote := string(gitTestRaw(t, remote, "show", "main:"+sess.RawPath))
	if !strings.Contains(remoteNote, "Fourth offline change") {
		t.Fatalf("remote note missing offline update:\n%s", remoteNote)
	}
	after, err := a.Store.PendingGitTxns()
	if err != nil || len(after) != 0 {
		t.Fatalf("pending txn should be reconciled after retry: txns=%+v err=%v", after, err)
	}
}

func TestP1CRemoteLegacyRawNoteDoesNotBlockPublish(t *testing.T) {
	e := setupRegressionEnv(t)
	created := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-legacy.jsonl", "p1c-legacy", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	remote := initGitVault(t, e)
	a.Cfg.Git.AutoPublish = true
	a.Cfg.Git.RetryLimit = 2
	a.Cfg.Git.RetryBackoffSeconds = 1
	if res, err := a.Scan(false); err != nil || res.AutoPublish == nil || !res.AutoPublish.Pushed {
		t.Fatalf("initial scan res=%+v err=%v", res, err)
	}

	// Another writer adds an older vault note without an s2o management block.
	peer := filepath.Join(e.tmp, "peer-legacy")
	peerClone(t, remote, peer)
	legacy := filepath.Join(peer, "raw-sessions", "old-device", "legacy-note.md")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("# Legacy note\n\nwritten before s2o management blocks\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, peer, "add", "-A")
	gitTest(t, peer, "commit", "-m", "add legacy raw note")
	gitTest(t, peer, "push", "origin", "main")

	// The local installation keeps publishing while preserving the legacy note.
	writePiSession(t, e.piRoot, "2026-p1c-legacy.jsonl", "p1c-legacy", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
		{id: "u4", role: "user", text: "Fourth local update about Go", at: created.Add(4 * time.Second)},
	}, nil)
	res, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.AutoPublish == nil || !res.AutoPublish.Pushed {
		t.Fatalf("publish with legacy remote note failed: res=%+v issues=%+v", res.AutoPublish, res.Issues)
	}
	legacyRel := "raw-sessions/old-device/legacy-note.md"
	if got := gitTest(t, remote, "show", "main:"+legacyRel); !strings.Contains(got, "written before s2o management blocks") {
		t.Fatalf("legacy note lost or changed:\n%s", got)
	}
}

func TestP1CLegacyUntrackedProjectNotePreserved(t *testing.T) {
	e := setupRegressionEnv(t)
	if err := os.MkdirAll(filepath.Dir(e.projectNote), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := "# demo\n\n- old legacy index that must not be overwritten\n"
	if err := os.WriteFile(e.projectNote, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	writePiSession(t, e.piRoot, "2026-p1c-project.jsonl", "p1c-project", e.projectDir, created, []piMsg{
		{id: "u1", role: "user", text: "First Go question", at: created.Add(time.Second)},
		{id: "u2", role: "user", text: "Second SQLite question", at: created.Add(2 * time.Second)},
		{id: "u3", role: "user", text: "Third Docker question", at: created.Add(3 * time.Second)},
	}, nil)
	a := e.initApp(t)
	defer a.Close()
	res, err := a.Scan(false)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Conflicts != 0 || res.Archived != 1 {
		t.Fatalf("scan res=%+v", res)
	}
	got, err := os.ReadFile(e.projectNote)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != legacy {
		t.Fatalf("legacy project note was overwritten:\n%s", got)
	}
}
