package center

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/app"
	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/ingest"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type testEnv struct {
	root       string
	serveRoot  string
	stateDB    string
	vault      string
	remote     string
	cfgPath    string
	rulesPath  string
	projectDir string
	cfg        *ingest.Config
	st         *store.Store
	ing        *ingest.Ingester
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setupTestEnv(t *testing.T, rulesV1 string, processCfg ingest.ProcessConfig) *testEnv {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	e := &testEnv{
		root:       root,
		serveRoot:  filepath.Join(root, "dav"),
		stateDB:    filepath.Join(root, "state.db"),
		vault:      filepath.Join(root, "vault"),
		remote:     filepath.Join(root, "remote.git"),
		cfgPath:    filepath.Join(root, "config.yaml"),
		rulesPath:  filepath.Join(root, "rules.yaml"),
		projectDir: filepath.Join(root, "project-one"),
	}
	for _, d := range []string{filepath.Join(e.serveRoot, "dev-1", "inbox"), e.projectDir, e.vault, e.remote} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGitT(t, e.remote, "init", "--bare")
	runGitT(t, e.vault, "init", "-b", "main")
	runGitT(t, e.vault, "config", "user.name", "Test User")
	runGitT(t, e.vault, "config", "user.email", "test@example.com")
	runGitT(t, e.vault, "commit", "--allow-empty", "-m", "initial")
	runGitT(t, e.vault, "remote", "add", "origin", e.remote)
	runGitT(t, e.vault, "push", "-u", "origin", "main")
	if err := os.WriteFile(filepath.Join(e.vault, "unrelated-local.txt"), []byte("keep me\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.rulesPath, []byte(rulesV1), 0o600); err != nil {
		t.Fatal(err)
	}
	if processCfg.MaxAttempts == 0 {
		processCfg.MaxAttempts = 3
	}
	if processCfg.RetryBackoffSeconds == 0 {
		processCfg.RetryBackoffSeconds = 10
	}
	if processCfg.StaleAfterMinutes == 0 {
		processCfg.StaleAfterMinutes = 30
	}
	cfgIn := ingest.Config{
		Schema:          1,
		DeviceID:        "center",
		DeviceName:      "center-server",
		Timezone:        "UTC",
		ServeRoot:       e.serveRoot,
		StateDB:         e.stateDB,
		ArchiveDir:      filepath.Join(root, "archive"),
		QuarantineDir:   filepath.Join(root, "quarantine"),
		WorkDir:         filepath.Join(root, "work"),
		VaultRepo:       e.vault,
		RawSessionsDir:  "raw/sessions",
		RedactRulesPath: e.rulesPath,
		Projects:        []config.Project{{Name: "project-one", Path: e.projectDir}},
		Git: config.GitConfig{
			Remote: "origin", Branch: "main", UserName: "Test User", UserEmail: "test@example.com",
			RetryLimit: 3, RetryBackoffSeconds: 1,
		},
		Process: processCfg,
	}
	raw, err := yaml.Marshal(&cfgIn)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ingest.LoadConfig(e.cfgPath)
	if err != nil {
		t.Fatalf("load config: %v\n%s", err, raw)
	}
	st, err := store.Open(cfg.StateDB)
	if err != nil {
		t.Fatal(err)
	}
	ing, err := ingest.New(cfg, st)
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	e.cfg = cfg
	e.st = st
	e.ing = ing
	t.Cleanup(func() { _ = st.Close() })
	return e
}

func writeSessionJSONL(t *testing.T, dir, name, id, cwd string, texts []string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	created := time.Date(2025, 8, 3, 10, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	header := map[string]any{
		"type": "session", "version": 3, "id": id, "timestamp": created.Format(time.RFC3339), "cwd": cwd,
	}
	b, _ := yaml.Marshal(header) // avoid unused; replaced below
	_ = b
	enc := func(v any) {
		line, _ := marshalJSON(v)
		buf.Write(line)
		buf.WriteByte('\n')
	}
	enc(header)
	prev := ""
	for i, text := range texts {
		role := "user"
		if i == 1 {
			role = "assistant"
		}
		id := fmt.Sprintf("m%d", i+1)
		entry := map[string]any{
			"type": "message", "id": id,
			"message": map[string]any{
				"role": role, "content": text,
				"timestamp": created.Add(time.Duration(i+1) * time.Second).Format(time.RFC3339),
			},
		}
		if prev != "" {
			entry["parentId"] = prev
		}
		prev = id
		enc(entry)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func marshalJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

func placeBundle(t *testing.T, e *testEnv, deviceID, sourceID, sessionFile, runID string) string {
	t.Helper()
	name, data := buildBundle(t, deviceID, sourceID, sessionFile, runID)
	return placeBundlePayload(t, e, deviceID, name, data, runID)
}

func placeBundlePayload(t *testing.T, e *testEnv, deviceID, name string, data []byte, runID string) string {
	t.Helper()
	inbox := filepath.Join(e.serveRoot, deviceID, "inbox")
	if err := os.MkdirAll(inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, name), data, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.root, "bundle-cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, "bundle-cache", runID+"-"+name), data, 0o640); err != nil {
		t.Fatal(err)
	}
	return name
}

func buildBundle(t *testing.T, deviceID, sourceID, sessionFile, runID string) (string, []byte) {
	t.Helper()
	manifest := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		DeviceID:      deviceID,
		DeviceName:    "laptop",
		CapturedAt:    "2026-12-29T12:00:00Z",
		Slot:          "20261229T1200",
		Timezone:      "UTC",
		FullSnapshot:  true,
		RunID:         runID,
		BundleIndex:   1,
		BundleCount:   1,
		Sources:       []bundle.Source{{ID: sourceID, Agent: "pi", RootHint: "/root/.pi/agent/sessions"}},
	}
	return buildBundleWithManifest(t, manifest, sessionFile)
}

func buildBundleWithManifest(t *testing.T, manifest bundle.Manifest, sessionFile string) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	_, sha, err := bundle.Pack(manifest, []bundle.FileInput{{
		SourceID: manifest.Sources[0].ID, Agent: manifest.Sources[0].Agent, RelativePath: filepath.Base(sessionFile), Path: sessionFile,
	}}, &buf, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	name, err := bundle.BundleName(manifest.Slot, manifest.BundleIndex, sha)
	if err != nil {
		t.Fatal(err)
	}
	return name, append([]byte(nil), buf.Bytes()...)
}

func vaultNoteForSource(t *testing.T, st *store.Store, agent, sourceID string) (string, string) {
	t.Helper()
	var sess *store.Session
	sessions, err := st.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	for i := range sessions {
		s := sessions[i]
		if s.Agent == agent && s.SourceID == sourceID {
			cp := s
			sess = &cp
			break
		}
	}
	if sess == nil {
		t.Fatalf("session %s/%s not found in state", agent, sourceID)
	}
	return sess.RawPath, sess.Project
}

const rulesV1 = `version: "1"
rules:
  - id: GITHUB_TOKEN
    pattern: '\bgh[pousr]_[A-Za-z0-9]{20,}\b'
    replacement: '[REDACTED:GITHUB_TOKEN]'
`

func TestCenterEndToEndProcessAndDuplicate(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", "pi-center-1", e.projectDir, []string{
		"Please fix Go and protect ghp_abcdefghijklmnopqrstuvwxyz1234567890",
		"Assistant answer with TOPSECRET-123456 and SQLite",
		"Second user question about Go",
		"Third user question about Go",
	})
	firstName := placeBundle(t, e, "dev-1", "pi-main", src, "run-1")

	ctx := context.Background()
	sum, err := e.ing.Run(ctx, ingest.Options{})
	if err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if sum.Archived != 1 || sum.Jobs != 1 {
		t.Fatalf("unexpected ingest summary: %+v", sum)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	ps, err := proc.Process(ctx, 0)
	if err != nil {
		t.Fatalf("process: %v", err)
	}
	if ps.Claimed != 1 || ps.Succeeded != 1 || ps.Failed != 0 {
		t.Fatalf("unexpected process summary: %+v", ps)
	}
	batch, err := e.st.GetIngestBatchByID(1)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Status != store.IngestStatusProcessed {
		t.Fatalf("batch status = %s, want processed", batch.Status)
	}
	rawPath, project := vaultNoteForSource(t, e.st, "pi", "pi-center-1")
	if project != "project-one" {
		t.Fatalf("project = %q", project)
	}
	note, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(rawPath)))
	if err != nil {
		t.Fatalf("read note: %v", err)
	}
	if strings.Contains(string(note), "ghp_abcdefghijklmnopqrstuvwxyz1234567890") {
		t.Fatalf("note contains unredacted token:\n%s", note)
	}
	if !strings.Contains(string(note), "[REDACTED:GITHUB_TOKEN]") || !strings.Contains(string(note), "TOPSECRET-123456") {
		t.Fatalf("unexpected note content:\n%s", note)
	}
	if _, err := os.Stat(filepath.Join(e.vault, "raw", "sessions")); err != nil {
		t.Fatalf("raw sessions dir missing: %v", err)
	}
	// Unrelated local vault file must not be overwritten or deleted.
	unrelated, err := os.ReadFile(filepath.Join(e.vault, "unrelated-local.txt"))
	if err != nil || string(unrelated) != "keep me\n" {
		t.Fatalf("unrelated file changed: %q err=%v", unrelated, err)
	}
	// Published to the bare remote.
	remoteLog := runGitT(t, e.remote, "log", "--oneline", "main")
	if !strings.Contains(remoteLog, "s2o-server process") || strings.Count(remoteLog, "\n") < 1 {
		t.Fatalf("unexpected remote log:\n%s", remoteLog)
	}
	commitCount := strings.Count(remoteLog, "\n") + 1

	// Duplicate upload returns duplicate and creates no second job.
	dupData, err := os.ReadFile(filepath.Join(e.root, "bundle-cache", "run-1-"+firstName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.serveRoot, "dev-1", "inbox", firstName), dupData, 0o640); err != nil {
		t.Fatal(err)
	}
	sum2, err := e.ing.Run(ctx, ingest.Options{})
	if err != nil {
		t.Fatalf("second ingest: %v", err)
	}
	if sum2.Duplicates != 1 || sum2.Jobs != 0 {
		t.Fatalf("duplicate ingest summary: %+v", sum2)
	}
	jobs, err := e.st.ListProcessJobs("")
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs=%d err=%v", len(jobs), err)
	}
	ps2, err := proc.Process(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if ps2.Claimed != 0 {
		t.Fatalf("duplicate run claimed jobs: %+v", ps2)
	}
	remoteLog2 := runGitT(t, e.remote, "log", "--oneline", "main")
	if strings.Count(remoteLog2, "\n")+1 != commitCount {
		t.Fatalf("duplicate processing created new commit:\n%s", remoteLog2)
	}
}

func TestCenterRulesRescanDetectsChange(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", "pi-rules-1", e.projectDir, []string{
		"Keep TOPSECRET-123456 and ghp_abcdefghijklmnopqrstuvwxyz1234567890 safe",
		"Assistant answer",
		"Second user question",
		"Third user question",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-rules-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := proc.Process(ctx, 0); err != nil || ps.Succeeded != 1 {
		t.Fatalf("initial process: %+v err=%v", ps, err)
	}
	rawPath, _ := vaultNoteForSource(t, e.st, "pi", "pi-rules-1")
	noteFile := filepath.Join(e.vault, filepath.FromSlash(rawPath))
	before, err := os.ReadFile(noteFile)
	if err != nil {
		t.Fatal(err)
	}
	// Update rules to redact TOPSECRET; re-scanning existing archived raw data
	// must detect the hit and retain the old note until reviewed.
	rulesV2 := `version: "2"
rules:
  - id: GITHUB_TOKEN
    pattern: '\bgh[pousr]_[A-Za-z0-9]{20,}\b'
    replacement: '[REDACTED:GITHUB_TOKEN]'
  - id: TOPSECRET
    pattern: 'TOPSECRET-[0-9]+'
    replacement: '[REDACTED:TOPSECRET]'
`
	if err := os.WriteFile(e.rulesPath, []byte(rulesV2), 0o600); err != nil {
		t.Fatal(err)
	}
	// Reload config so the new rules engine is used.
	cfg2, err := ingest.LoadConfig(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	proc2, err := NewProcessor(cfg2, e.st)
	if err != nil {
		t.Fatal(err)
	}
	res, err := proc2.ProcessDevice(ctx, "dev-1")
	if err == nil || !strings.Contains(err.Error(), "redaction rules changed") {
		t.Fatalf("expected rules change block, got err=%v res=%+v", err, res)
	}
	if res == nil || res.Scan == nil || res.Scan.RulesHits != 1 || res.Scan.RulesRetained != 1 {
		t.Fatalf("expected rules hit/retained, got %+v", res)
	}
	after, err := os.ReadFile(noteFile)
	if err != nil || string(after) != string(before) {
		t.Fatalf("retained note changed: err=%v", err)
	}
}

func TestCenterBadBundleQuarantinedAndQueueRetry(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{MaxAttempts: 2, RetryBackoffSeconds: 10, StaleAfterMinutes: 30})
	inbox := filepath.Join(e.serveRoot, "dev-1", "inbox")
	if err := os.WriteFile(filepath.Join(inbox, "bad.tar.gz"), []byte("not a bundle"), 0o640); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sum, err := e.ing.Run(ctx, ingest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Quarantined != 1 || sum.Jobs != 0 {
		t.Fatalf("unexpected ingest summary: %+v", sum)
	}
	raw, _ := e.st.ListRawFiles("")
	jobs, _ := e.st.ListProcessJobs("")
	if len(raw) != 0 || len(jobs) != 0 {
		t.Fatalf("bad bundle created raw or jobs: raw=%d jobs=%d", len(raw), len(jobs))
	}
	batches, _ := e.st.ListIngestBatches()
	if len(batches) != 1 || batches[0].Status != store.IngestStatusQuarantined {
		t.Fatalf("bad bundle batch status: %+v", batches)
	}
	_ = fmt.Sprint()

	// Valid bundle but corrupt its archived blob to force processing failures.
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", "pi-retry-1", e.projectDir, []string{
		"First", "Second", "Third",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-retry-1")
	// Bad bundle was moved out of inbox by ingest quarantine.
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	blobs, err := e.st.ListRawBlobs()
	if err != nil || len(blobs) != 1 {
		t.Fatalf("blobs=%v err=%v", blobs, err)
	}
	if err := os.Remove(filepath.Join(e.cfg.ArchiveDir, filepath.FromSlash(blobs[0].Path))); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2025, 9, 1, 12, 0, 0, 0, time.UTC)
	proc.Now = func() time.Time { return now }
	ps1, err := proc.Process(ctx, 0)
	if err != nil {
		t.Fatalf("process retry 1: %v", err)
	}
	if ps1.Claimed != 1 || ps1.Retried != 1 || ps1.Failed != 0 {
		t.Fatalf("unexpected retry summary: %+v", ps1)
	}
	jobs, _ = e.st.ListProcessJobs("")
	if len(jobs) != 1 || jobs[0].Attempts != 1 || jobs[0].Status != store.JobStatusPending || jobs[0].NextRetryAt == "" {
		t.Fatalf("unexpected job after retry: %+v", jobs)
	}
	// Not due yet.
	ps2, err := proc.Process(ctx, 0)
	if err != nil || ps2.Claimed != 0 {
		t.Fatalf("job should not be due yet: %+v err=%v", ps2, err)
	}
	now = now.Add(11 * time.Second)
	ps3, err := proc.Process(ctx, 0)
	if err != nil {
		t.Fatalf("process retry 2: %v", err)
	}
	if ps3.Claimed != 1 || ps3.Failed != 1 {
		t.Fatalf("expected final failure: %+v", ps3)
	}
	jobs, _ = e.st.ListProcessJobs("")
	if len(jobs) != 1 || jobs[0].Attempts != 2 || jobs[0].Status != store.JobStatusFailed {
		t.Fatalf("unexpected final job: %+v", jobs)
	}
}

func TestCenterRemoteAheadAndStaleRecovery(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{StaleAfterMinutes: 30})
	ctx := context.Background()
	mkSession := func(id string, texts []string) string {
		return writeSessionJSONL(t, filepath.Join(e.root, "src", id), "session.jsonl", id, e.projectDir, texts)
	}
	placeBundle(t, e, "dev-1", "pi-main", mkSession("pi-ahead-1", []string{"One", "Answer", "Two", "Three"}), "run-a-1")
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := proc.Process(ctx, 0); err != nil || ps.Succeeded != 1 {
		t.Fatalf("initial process: %+v err=%v", ps, err)
	}
	// Advance the remote from another clone with an unrelated file.
	other := filepath.Join(e.root, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, e.root, "clone", "-b", "main", e.remote, other)
	runGitT(t, other, "config", "user.name", "Other")
	runGitT(t, other, "config", "user.email", "other@example.com")
	if err := os.WriteFile(filepath.Join(other, "remote-only.md"), []byte("remote content\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	runGitT(t, other, "add", "remote-only.md")
	runGitT(t, other, "commit", "-m", "remote ahead")
	runGitT(t, other, "push", "origin", "main")

	// Second bundle creates a pending job; simulate a prior worker crash by
	// claiming it and leaving it running.
	placeBundle(t, e, "dev-1", "pi-main", mkSession("pi-ahead-2", []string{"Four", "Answer", "Five", "Six"}), "run-a-2")
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2025, 10, 1, 12, 0, 0, 0, time.UTC)
	job, ok, err := e.st.ClaimProcessJob("process", now)
	if err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	if job.Status != store.JobStatusRunning {
		t.Fatalf("claimed job status=%s", job.Status)
	}
	proc.Now = func() time.Time { return now.Add(31 * time.Minute) }
	ps, err := proc.Process(ctx, 0)
	if err != nil {
		t.Fatalf("recover process: %v", err)
	}
	if ps.Recovered != 1 || ps.Claimed < 1 || ps.Succeeded != 1 {
		t.Fatalf("stale recovery summary: %+v", ps)
	}
	if _, err := os.Stat(filepath.Join(e.vault, "remote-only.md")); err != nil {
		t.Fatalf("remote-ahead file missing in vault: %v", err)
	}
	remoteLog := runGitT(t, e.remote, "log", "--oneline", "main")
	if !strings.Contains(remoteLog, "remote ahead") || !strings.Contains(remoteLog, "s2o-server process") {
		t.Fatalf("unexpected merged remote log:\n%s", remoteLog)
	}
	if _, err := os.Stat(filepath.Join(e.vault, "unrelated-local.txt")); err != nil {
		t.Fatalf("unrelated local file disappeared: %v", err)
	}
}

func TestCenterUsesPerDeviceHostnameAndStaticIP(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "host-session.jsonl", "pi-host-1", e.projectDir, []string{
		"Host naming test", "Assistant", "Second question", "Third question",
	})
	manifest := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		DeviceID:      "dev-1",
		DeviceName:    "center-dev-1",
		Hostname:      "lxd-ubu2204",
		IPAddress:     "192.168.2.97",
		IPStatic:      true,
		CapturedAt:    "2026-12-29T12:00:00Z",
		Slot:          "20261229T1200",
		Timezone:      "UTC",
		FullSnapshot:  true,
		RunID:         "run-host-1",
		BundleIndex:   1,
		BundleCount:   1,
		Sources:       []bundle.Source{{ID: "pi-main", Agent: "pi", RootHint: "/root/.pi/agent/sessions"}},
	}
	name, data := buildBundleWithManifest(t, manifest, src)
	placeBundlePayload(t, e, "dev-1", name, data, "run-host-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	dev, err := e.st.GetDevice("dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if dev.DeviceName != "lxd-ubu2204-192.168.2.97" {
		t.Fatalf("device display name=%q want lxd-ubu2204-192.168.2.97", dev.DeviceName)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := proc.Process(ctx, 0); err != nil || ps.Succeeded != 1 {
		t.Fatalf("process: %+v err=%v", ps, err)
	}
	rawPath, _ := vaultNoteForSource(t, e.st, "pi", "pi-host-1")
	if !strings.Contains(rawPath, "/lxd-ubu2204-192.168.2.97/") || strings.Contains(rawPath, "center") {
		t.Fatalf("raw path=%q, want device hostname-ip segment", rawPath)
	}
}

func TestCenterRawArchiveRebuildsDerivedHistory(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", "pi-rebuild-1", e.projectDir, []string{
		"Rebuild history with Go and ghp_abcdefghijklmnopqrstuvwxyz1234567890",
		"Assistant answer survives",
		"Second user question about SQLite",
		"Third user question about Go",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-rebuild-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := proc.Process(ctx, 0); err != nil || ps.Succeeded != 1 {
		t.Fatalf("initial process: %+v err=%v", ps, err)
	}
	rawPath, project := vaultNoteForSource(t, e.st, "pi", "pi-rebuild-1")
	if project != "project-one" {
		t.Fatalf("project = %q", project)
	}
	// Drop every derived structure: sessions/messages/overrides/managed files,
	// rendered notes and the materialized work view. Only raw_files/raw_blobs
	// and the content-addressed archive remain.
	if err := e.st.ReplaceDerivedIndex(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(e.cfg.WorkDir, "dev-1")); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(e.vault, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".md") {
			return os.Remove(path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	proc2, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	res, err := proc2.ProcessDevice(ctx, "dev-1")
	if err != nil {
		t.Fatalf("rebuild from raw archive: %v", err)
	}
	if res.Files != 1 || res.Sources != 1 || res.Scan == nil || res.Scan.Archived < 1 {
		t.Fatalf("unexpected rebuild result: %+v scan=%+v", res, res.Scan)
	}
	rawPath2, project2 := vaultNoteForSource(t, e.st, "pi", "pi-rebuild-1")
	if project2 != "project-one" || rawPath2 != rawPath {
		t.Fatalf("rebuilt location = %q/%q, want %q/%q", project2, rawPath2, "project-one", rawPath)
	}
	note, err := os.ReadFile(filepath.Join(e.vault, filepath.FromSlash(rawPath2)))
	if err != nil {
		t.Fatalf("read rebuilt note: %v", err)
	}
	text := string(note)
	if strings.Contains(text, "ghp_abcdefghijklmnopqrstuvwxyz1234567890") || !strings.Contains(text, "[REDACTED:GITHUB_TOKEN]") {
		t.Fatalf("rebuilt note redaction failed:\n%s", text)
	}
	if !strings.Contains(text, "Assistant answer survives") || !strings.Contains(text, "Third user question about Go") {
		t.Fatalf("rebuilt note is missing session history:\n%s", text)
	}
	if _, err := os.Stat(filepath.Join(e.vault, "unrelated-local.txt")); err != nil {
		t.Fatalf("unrelated file disappeared: %v", err)
	}
}

func TestCenterOfflineDefaultsAndNoModelCalls(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	if e.cfg.TitleModel.Enabled() || e.cfg.Enhancement.Enabled {
		t.Fatalf("default center config should disable models: title=%+v enhancement=%+v", e.cfg.TitleModel, e.cfg.Enhancement)
	}
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", "pi-offline-1", e.projectDir, []string{
		"Offline Go session", "Assistant", "Second question", "Third question",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-offline-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := proc.Process(ctx, 0); err != nil || ps.Succeeded != 1 {
		t.Fatalf("offline process: %+v err=%v", ps, err)
	}
	day := time.Now().UTC().Format("2006-01-02")
	if used, err := e.st.ModelCallsUsed(e.cfg.DeviceID, day); err != nil || used != 0 {
		t.Fatalf("offline model calls used=%d err=%v", used, err)
	}
	mat, err := MaterializeDevice(ctx, e.cfg, e.st, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	appCfg, err := BuildAppConfig(e.cfg, "dev-1", mat.ExtraSources)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.OpenWithStore(appCfg, e.cfg.StateDB, e.st)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.EnhanceSession(ctx, "pi", "pi-offline-1"); err == nil || !strings.Contains(err.Error(), "enhancement is disabled") {
		t.Fatalf("expected enhancement disabled error, got %v", err)
	}
	preview, err := a.Backfill(ctx, app.BackfillOptions{Preview: true})
	if err != nil || preview.Status != "preview" || preview.Processed != 1 {
		t.Fatalf("offline backfill preview=%+v err=%v", preview, err)
	}
}

func writeCenterChatResponse(t *testing.T, w http.ResponseWriter, content string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	b, err := json.Marshal(map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"content": content}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(b)
}

func TestCenterServerModelStorageAndHumanDecisionsPersist(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	var titleCalls, enhanceCalls atomic.Int32
	titleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		titleCalls.Add(1)
		writeCenterChatResponse(t, w, "Model Title")
	}))
	defer titleSrv.Close()
	enhanceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enhanceCalls.Add(1)
		writeCenterChatResponse(t, w, `{"suggestions":[{"concept_id":"go","evidence":["m1"],"confidence":0.9}]}`)
	}))
	defer enhanceSrv.Close()
	e.cfg.TitleModel = config.TitleModelConfig{
		BaseURL: titleSrv.URL + "/v1", Model: "title-model", APIKey: "test-key", TimeoutSeconds: 5,
	}
	e.cfg.Enhancement = config.EnhancementConfig{
		Enabled: true, ConsentGeneration: 1, Provider: "openai-compatible",
		BaseURL: enhanceSrv.URL + "/v1", Model: "test-model", APIKey: "test-key",
		TimeoutSeconds: 5, DailyBudget: 1, InputRuneLimit: 8000,
	}
	const sourceID = "pi-model-1"
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", sourceID, e.projectDir, []string{
		"Go migration plan with ghp_abcdefghijklmnopqrstuvwxyz1234567890",
		"Assistant model answer",
		"Second question about SQLite",
		"Third question about Go",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-model-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if ps, err := proc.Process(ctx, 0); err != nil || ps.Succeeded != 1 {
		t.Fatalf("process: %+v err=%v", ps, err)
	}
	if titleCalls.Load() != 1 {
		t.Fatalf("title model calls=%d, want 1", titleCalls.Load())
	}
	sess, err := e.st.GetSessionBySource("pi", sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if sess.Title != "Model Title" {
		t.Fatalf("stored session title=%q, want Model Title", sess.Title)
	}

	mat, err := MaterializeDevice(ctx, e.cfg, e.st, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	appCfg, err := BuildAppConfig(e.cfg, "dev-1", mat.ExtraSources)
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.OpenWithStore(appCfg, e.cfg.StateDB, e.st)
	if err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	a.Now = func() time.Time { return fixedNow }
	day := fixedNow.Format("2006-01-02")
	res, err := a.EnhanceSession(ctx, "pi", sourceID)
	if err != nil {
		t.Fatalf("EnhanceSession: %v", err)
	}
	if !res.ModelCall || res.CacheHit || enhanceCalls.Load() != 1 {
		t.Fatalf("unexpected enhancement call state: %+v calls=%d", res, enhanceCalls.Load())
	}
	if used, err := e.st.ModelCallsUsed(e.cfg.DeviceID, day); err != nil || used != 1 {
		t.Fatalf("central model calls used=%d err=%v", used, err)
	}
	suggestions, err := e.st.ListModelSuggestions("pi", sourceID)
	if err != nil || len(suggestions) != 1 || suggestions[0].ConceptID != "go" {
		t.Fatalf("suggestions=%+v err=%v", suggestions, err)
	}
	// Second run is served from the central cache and consumes no budget.
	res2, err := a.EnhanceSession(ctx, "pi", sourceID)
	if err != nil || !res2.CacheHit || res2.ModelCall || enhanceCalls.Load() != 1 {
		t.Fatalf("cached enhancement=%+v err=%v calls=%d", res2, err, enhanceCalls.Load())
	}
	if err := a.DecideEnhancement("pi", sourceID, "go", "", "rejected", "not useful"); err != nil {
		t.Fatalf("decide enhancement: %v", err)
	}
	msgs, err := e.st.ListMessages(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	messageKey := ""
	for _, m := range msgs {
		if m.Role != "user" {
			messageKey = m.MessageID
			break
		}
	}
	if messageKey == "" {
		t.Fatal("no non-user message found for override")
	}
	ov, err := a.OverrideMessage(sourceID, messageKey, "exclude", "manual decision")
	if err != nil || !ov.NoteUpdated {
		t.Fatalf("override message=%+v err=%v", ov, err)
	}
	// Effective input changed, so the cached response no longer applies; the
	// central UTC-day budget of 1 must block a second model call.
	if _, err := a.EnhanceSession(ctx, "pi", sourceID); !errors.Is(err, store.ErrBudgetExhausted) {
		t.Fatalf("expected central budget exhaustion, got %v", err)
	}
	preview, err := a.Backfill(ctx, app.BackfillOptions{Preview: true})
	if err != nil || preview.Status != "preview" || preview.RunID != 0 {
		t.Fatalf("backfill preview=%+v err=%v", preview, err)
	}
	confirmed, err := a.Backfill(ctx, app.BackfillOptions{Confirm: true})
	if err != nil || confirmed.Status != "completed" || confirmed.RunID == 0 {
		t.Fatalf("backfill confirm=%+v err=%v", confirmed, err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen the app against the same central store/config: decisions, overrides,
	// budget accounting and backfill run must survive in server storage.
	a2, err := app.OpenWithStore(appCfg, e.cfg.StateDB, e.st)
	if err != nil {
		t.Fatal(err)
	}
	defer a2.Close()
	a2.Now = func() time.Time { return fixedNow }
	suggestions, err = e.st.ListModelSuggestions("pi", sourceID)
	if err != nil || len(suggestions) != 1 || suggestions[0].Status != "rejected" || suggestions[0].Reason != "not useful" {
		t.Fatalf("persisted decisions=%+v err=%v", suggestions, err)
	}
	overrides, err := e.st.ListMessageOverrides(sess.ID)
	if err != nil || len(overrides) != 1 || overrides[0].MessageID != messageKey || overrides[0].Action != "exclude" {
		t.Fatalf("persisted overrides=%+v err=%v", overrides, err)
	}
	if used, err := e.st.ModelCallsUsed(e.cfg.DeviceID, day); err != nil || used != 1 {
		t.Fatalf("persisted model calls used=%d err=%v", used, err)
	}
	run, err := e.st.LatestBackfillRun("")
	if err != nil || run.ID != confirmed.RunID || run.Status != "completed" {
		t.Fatalf("persisted backfill run=%+v err=%v", run, err)
	}
}

var _ = errors.Is

func TestMaterializeDevicePrefixesDSHSessionPaths(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{})
	rel := "--home-gao-temp--/2026-12-31T00-00-00-000Z_abc/session.jsonl"
	srcRoot := t.TempDir()
	src := filepath.Join(srcRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("{}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	manifest := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		DeviceID:      "dev-1",
		DeviceName:    "laptop",
		CapturedAt:    "2026-12-29T12:00:00Z",
		Slot:          "20261229T1200",
		Timezone:      "UTC",
		FullSnapshot:  true,
		RunID:         "run-dsh-root",
		BundleIndex:   1,
		BundleCount:   1,
		Sources:       []bundle.Source{{ID: "dsh-main", Agent: "dsh"}},
	}
	var buf bytes.Buffer
	_, sha, err := bundle.Pack(manifest, []bundle.FileInput{{
		SourceID: "dsh-main", Agent: "dsh", RelativePath: rel, Path: src,
	}}, &buf, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	name, err := bundle.BundleName(manifest.Slot, manifest.BundleIndex, sha)
	if err != nil {
		t.Fatal(err)
	}
	placeBundlePayload(t, e, "dev-1", name, append([]byte(nil), buf.Bytes()...), manifest.RunID)
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	mat, err := MaterializeDevice(ctx, e.cfg, e.st, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(mat.WorkRoot, "dsh-main", "sessions", filepath.FromSlash(rel))
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("materialized DSH session not under sessions/: %v", err)
	}
}

func TestCenterProcessDeviceRetriesWhenTagGenerationFails(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{MaxAttempts: 2, RetryBackoffSeconds: 10, StaleAfterMinutes: 30})
	var tagOK atomic.Bool
	tagSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tagOK.Load() {
			writeCenterChatResponse(t, w, "this is not a valid tag response")
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "FINAL|") {
			writeCenterChatResponse(t, w, "FINAL|go|primary|develop|0.95|m1|Go migration plan")
		} else {
			writeCenterChatResponse(t, w, "TAG|Go|technology|primary|develop|0.95|m1|Go migration plan")
		}
	}))
	defer tagSrv.Close()
	if err := e.st.SetMeta("tech_taxonomy_version", "test-taxonomy"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertTechTaxonomyEntry(store.TechTaxonomyEntry{
		CanonicalID: "go", Name: "Go", Category: "language", Tag: "go",
	}); err != nil {
		t.Fatal(err)
	}
	e.cfg.Taxonomy = config.TaxonomyConfig{
		Enabled: true, BaseURL: tagSrv.URL + "/v1", Model: "tag-model", APIKey: "test-key",
		TimeoutSeconds: 5, PromptVersion: "test-tags",
	}
	const sourceID = "pi-tag-failure-1"
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", sourceID, e.projectDir, []string{
		"Go migration plan",
		"Assistant answer",
		"Second question about Go",
		"Third question about SQLite",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-tag-failure-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2025, 9, 1, 12, 0, 0, 0, time.UTC)
	proc.Now = func() time.Time { return now }
	ps1, err := proc.Process(ctx, 0)
	if err != nil || ps1.Claimed != 1 || ps1.Retried != 1 {
		t.Fatalf("first attempt summary=%+v err=%v", ps1, err)
	}
	now = now.Add(11 * time.Second)
	ps2, err := proc.Process(ctx, 0)
	if err != nil || ps2.Claimed != 1 || ps2.Failed != 1 {
		t.Fatalf("exhausted summary=%+v err=%v", ps2, err)
	}
	jobs, _ := e.st.ListProcessJobs("")
	if len(jobs) != 1 || jobs[0].Status != store.JobStatusFailed || jobs[0].Attempts != 2 {
		t.Fatalf("jobs after exhausted retries=%+v", jobs)
	}
	sess, err := e.st.GetSessionBySource("pi", sourceID)
	if err != nil {
		t.Fatal(err)
	}
	state, ok, err := e.st.GetSessionTagState(sess.ID)
	if err != nil || !ok || state.Status != "error" {
		t.Fatalf("tag state=%+v ok=%v err=%v", state, ok, err)
	}

	// A later batch must pick the session up again even after the previous
	// batch exhausted its retry budget.
	placeBundle(t, e, "dev-1", "pi-main", src, "run-tag-failure-2")
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	tagOK.Store(true)
	now = now.Add(11 * time.Second)
	ps3, err := proc.Process(ctx, 0)
	if err != nil || ps3.Claimed != 1 || ps3.Succeeded != 1 {
		t.Fatalf("next batch summary=%+v err=%v", ps3, err)
	}
	state, ok, err = e.st.GetSessionTagState(sess.ID)
	if err != nil || !ok || state.Status != "ok" {
		t.Fatalf("tag state after next batch=%+v ok=%v err=%v", state, ok, err)
	}
	tags, err := e.st.ListSessionTechTags(sess.ID)
	if err != nil || len(tags) != 1 || tags[0].CanonicalID != "go" {
		t.Fatalf("tags after next batch=%+v err=%v", tags, err)
	}
}

func TestCenterRetryFailedTagsWithoutNewBatch(t *testing.T) {
	e := setupTestEnv(t, rulesV1, ingest.ProcessConfig{MaxAttempts: 2, RetryBackoffSeconds: 10, StaleAfterMinutes: 30})
	var tagOK atomic.Bool
	tagSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tagOK.Load() {
			writeCenterChatResponse(t, w, "not a valid tag response")
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "FINAL|") {
			writeCenterChatResponse(t, w, "FINAL|go|primary|develop|0.95|m1|Go migration plan")
		} else {
			writeCenterChatResponse(t, w, "TAG|Go|technology|primary|develop|0.95|m1|Go migration plan")
		}
	}))
	defer tagSrv.Close()
	if err := e.st.SetMeta("tech_taxonomy_version", "test-taxonomy"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpsertTechTaxonomyEntry(store.TechTaxonomyEntry{
		CanonicalID: "go", Name: "Go", Category: "language", Tag: "go",
	}); err != nil {
		t.Fatal(err)
	}
	e.cfg.Taxonomy = config.TaxonomyConfig{
		Enabled: true, BaseURL: tagSrv.URL + "/v1", Model: "tag-model", APIKey: "test-key",
		TimeoutSeconds: 5, PromptVersion: "test-tags",
	}
	const sourceID = "pi-tag-periodic-retry-1"
	src := writeSessionJSONL(t, filepath.Join(e.root, "src"), "session.jsonl", sourceID, e.projectDir, []string{
		"Go migration plan",
		"Assistant answer",
		"Second question about Go",
		"Third question about SQLite",
	})
	placeBundle(t, e, "dev-1", "pi-main", src, "run-tag-periodic-retry-1")
	ctx := context.Background()
	if _, err := e.ing.Run(ctx, ingest.Options{}); err != nil {
		t.Fatal(err)
	}
	proc, err := NewProcessor(e.cfg, e.st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proc.ProcessDevice(ctx, "dev-1"); err == nil || !strings.Contains(err.Error(), "tag generation failed for 1 session(s)") {
		t.Fatalf("expected tag failure, got %v", err)
	}
	sess, err := e.st.GetSessionBySource("pi", sourceID)
	if err != nil {
		t.Fatal(err)
	}
	tagOK.Store(true)
	res, err := proc.RetryFailedTags(ctx)
	if err != nil || res.Attempted != 1 || res.Succeeded != 1 || res.Failed != 0 {
		t.Fatalf("RetryFailedTags res=%+v err=%v", res, err)
	}
	state, ok, err := e.st.GetSessionTagState(sess.ID)
	if err != nil || !ok || state.Status != "ok" {
		t.Fatalf("tag state=%+v ok=%v err=%v", state, ok, err)
	}
	tags, err := e.st.ListSessionTechTags(sess.ID)
	if err != nil || len(tags) != 1 || tags[0].CanonicalID != "go" {
		t.Fatalf("tags=%+v err=%v", tags, err)
	}
	res, err = proc.RetryFailedTags(ctx)
	if err != nil || res.Attempted != 0 {
		t.Fatalf("second RetryFailedTags res=%+v err=%v", res, err)
	}
}
