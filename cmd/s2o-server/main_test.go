package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flyhigao/session2obesidian/internal/bundle"
)

func captureRun(t *testing.T, args []string) (code int, stdout, stderr string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	code = run(args)
	_ = outW.Close()
	_ = errW.Close()
	os.Stdout, os.Stderr = oldOut, oldErr
	var outBuf, errBuf bytes.Buffer
	_, _ = io.Copy(&outBuf, outR)
	_, _ = io.Copy(&errBuf, errR)
	_ = outR.Close()
	_ = errR.Close()
	return code, outBuf.String(), errBuf.String()
}

func writeCLIConfig(t *testing.T) (cfgPath, serveRoot, stateDB string) {
	t.Helper()
	root := t.TempDir()
	serveRoot = filepath.Join(root, "dav")
	if err := os.MkdirAll(filepath.Join(serveRoot, "dev-1", "inbox"), 0o750); err != nil {
		t.Fatal(err)
	}
	stateDB = filepath.Join(root, "state.db")
	cfgPath = filepath.Join(root, "config.yaml")
	body := "schema: 1\n" +
		"device_id: center\n" +
		"device_name: center-server\n" +
		"timezone: Asia/Shanghai\n" +
		"serve_root: " + serveRoot + "\n" +
		"state_db: " + stateDB + "\n" +
		"archive_dir: " + filepath.Join(root, "archive") + "\n" +
		"quarantine_dir: " + filepath.Join(root, "quarantine") + "\n" +
		"work_dir: " + filepath.Join(root, "work") + "\n" +
		"limits:\n  max_bundle_bytes: 33554432\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath, serveRoot, stateDB
}

func TestConfigCheckJSON(t *testing.T) {
	cfg, _, _ := writeCLIConfig(t)
	code, out, errOut := captureRun(t, []string{"config-check", "--config", cfg, "--json"})
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, errOut)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, out)
	}
	if got["valid"] != true || got["device_id"] != "center" || got["max_bundle_bytes"].(float64) != 33554432 {
		t.Fatalf("unexpected output: %+v", got)
	}

	code, _, errOut = captureRun(t, []string{"config-check", "--config", filepath.Join(t.TempDir(), "missing.yaml"), "--json"})
	if code == 0 || !strings.Contains(errOut, "open config") {
		t.Fatalf("missing config: code=%d stderr=%s", code, errOut)
	}
}

func runGitCLI(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRunOnceProcessesAndPublishesVault(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	serveRoot := filepath.Join(root, "dav")
	vault := filepath.Join(root, "vault")
	remote := filepath.Join(root, "remote.git")
	projectDir := filepath.Join(root, "project-one")
	rulesPath := filepath.Join(root, "rules.yaml")
	cfgPath := filepath.Join(root, "config.yaml")
	stateDB := filepath.Join(root, "state.db")
	for _, d := range []string{filepath.Join(serveRoot, "dev-1", "inbox"), vault, remote, projectDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGitCLI(t, remote, "init", "--bare")
	runGitCLI(t, vault, "init", "-b", "main")
	runGitCLI(t, vault, "config", "user.name", "Test User")
	runGitCLI(t, vault, "config", "user.email", "test@example.com")
	runGitCLI(t, vault, "commit", "--allow-empty", "-m", "initial")
	runGitCLI(t, vault, "remote", "add", "origin", remote)
	runGitCLI(t, vault, "push", "-u", "origin", "main")
	if err := os.WriteFile(filepath.Join(vault, "unrelated-local.txt"), []byte("keep me\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulesPath, []byte("version: \"1\"\nrules:\n  - id: GITHUB_TOKEN\n    pattern: '\\bgh[pousr]_[A-Za-z0-9]{20,}\\b'\n    replacement: '[REDACTED:GITHUB_TOKEN]'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgBody := "schema: 1\n" +
		"device_id: center\n" +
		"device_name: center-server\n" +
		"timezone: UTC\n" +
		"serve_root: " + serveRoot + "\n" +
		"state_db: " + stateDB + "\n" +
		"archive_dir: " + filepath.Join(root, "archive") + "\n" +
		"quarantine_dir: " + filepath.Join(root, "quarantine") + "\n" +
		"work_dir: " + filepath.Join(root, "work") + "\n" +
		"vault_repo: " + vault + "\n" +
		"raw_sessions_dir: raw/sessions\n" +
		"redact_rules_path: " + rulesPath + "\n" +
		"sources_roots: []\n" +
		"projects:\n  - name: project-one\n    path: " + projectDir + "\n" +
		"git:\n  remote: origin\n  branch: main\n  user_name: Test User\n  user_email: test@example.com\n  retry_limit: 3\n  retry_backoff_seconds: 1\n" +
		"process:\n  max_attempts: 3\n  retry_backoff_seconds: 1\n  stale_after_minutes: 30\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}

	var session bytes.Buffer
	enc := func(v any) {
		line, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		session.Write(line)
		session.WriteByte('\n')
	}
	enc(map[string]any{"type": "session", "version": 3, "id": "pi-cli-1", "timestamp": "2025-08-03T10:00:00Z", "cwd": projectDir})
	messages := []struct{ role, text string }{
		{"user", "Please fix Go and protect ghp_abcdefghijklmnopqrstuvwxyz1234567890"},
		{"assistant", "Assistant answer about SQLite"},
		{"user", "Second question about Go"},
		{"user", "Third question about Go"},
	}
	prev := ""
	for i, m := range messages {
		id := "m" + string(rune('1'+i))
		entry := map[string]any{
			"type": "message", "id": id,
			"message": map[string]any{
				"role": m.role, "content": m.text,
				"timestamp": "2025-08-03T10:00:0" + string(rune('1'+i)) + "Z",
			},
		}
		if prev != "" {
			entry["parentId"] = prev
		}
		prev = id
		enc(entry)
	}
	srcPath := filepath.Join(root, "session.jsonl")
	if err := os.WriteFile(srcPath, session.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	manifest := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion, DeviceID: "dev-1", DeviceName: "laptop",
		CapturedAt: "2026-12-29T12:00:00Z", Slot: "20261229T1200", Timezone: "UTC",
		FullSnapshot: true, RunID: "run-cli-1", BundleIndex: 1, BundleCount: 1,
		Sources: []bundle.Source{{ID: "pi-main", Agent: "pi", RootHint: "/root/.pi/agent/sessions"}},
	}
	var bundleBuf bytes.Buffer
	_, sha, err := bundle.Pack(manifest, []bundle.FileInput{{
		SourceID: "pi-main", Agent: "pi", RelativePath: "pi-cli-1.jsonl", Path: srcPath,
	}}, &bundleBuf, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	name, err := bundle.BundleName("20261229T1200", 1, sha)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serveRoot, "dev-1", "inbox", name), bundleBuf.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := captureRun(t, []string{"run", "--config", cfgPath, "--once", "--json"})
	if code != 0 {
		t.Fatalf("run exit=%d stderr=%s", code, errOut)
	}
	var summary struct {
		Ingest struct {
			Scanned  int `json:"scanned"`
			Archived int `json:"archived"`
			Jobs     int `json:"jobs"`
		} `json:"ingest"`
		Process struct {
			Claimed   int `json:"claimed"`
			Succeeded int `json:"succeeded"`
			Failed    int `json:"failed"`
		} `json:"process"`
	}
	if err := json.Unmarshal([]byte(out), &summary); err != nil {
		t.Fatalf("decode run summary: %v\n%s", err, out)
	}
	if summary.Ingest.Archived != 1 || summary.Ingest.Jobs != 1 || summary.Process.Claimed != 1 || summary.Process.Succeeded != 1 || summary.Process.Failed != 0 {
		t.Fatalf("unexpected run summary: %+v\n%s", summary, out)
	}
	var notePath string
	if err := filepath.WalkDir(vault, func(path string, d os.DirEntry, err error) error {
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
			notePath = path
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if notePath == "" {
		t.Fatal("no published note found in vault")
	}
	note, err := os.ReadFile(notePath)
	if err != nil {
		t.Fatalf("read published note %s: %v", notePath, err)
	}
	if !strings.Contains(string(note), "[REDACTED:GITHUB_TOKEN]") || strings.Contains(string(note), "ghp_abcdefghijklmnopqrstuvwxyz1234567890") {
		t.Fatalf("published note redaction failed:\n%s", note)
	}
	if log := runGitCLI(t, remote, "log", "--oneline", "main"); !strings.Contains(log, "s2o-server process dev-1") {
		t.Fatalf("remote commit missing:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(vault, "unrelated-local.txt")); err != nil {
		t.Fatalf("unrelated local file disappeared: %v", err)
	}

	code, statusOut, statusErr := captureRun(t, []string{"status", "--config", cfgPath, "--json"})
	if code != 0 {
		t.Fatalf("status exit=%d stderr=%s", code, statusErr)
	}
	var status struct {
		Batches  int `json:"batches"`
		RawFiles int `json:"raw_files"`
	}
	if err := json.Unmarshal([]byte(statusOut), &status); err != nil {
		t.Fatalf("decode status: %v\n%s", err, statusOut)
	}
	if status.Batches != 1 || status.RawFiles != 1 {
		t.Fatalf("unexpected status after run: %+v\n%s", status, statusOut)
	}
}

func TestIngestOnceJSONAndStatus(t *testing.T) {
	cfg, serveRoot, stateDB := writeCLIConfig(t)
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "s1.jsonl")
	if err := os.WriteFile(srcFile, []byte("{\"msg\":\"hi\"}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	manifest := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		DeviceID:      "dev-1",
		DeviceName:    "laptop",
		CapturedAt:    "2026-12-29T12:00:00+08:00",
		Slot:          "20261229T1200",
		Timezone:      "Asia/Shanghai",
		FullSnapshot:  true,
		RunID:         "run-1",
		BundleIndex:   1,
		BundleCount:   1,
		Sources:       []bundle.Source{{ID: "pi-main", Agent: "pi", RootHint: "/root/.pi/agent/sessions"}},
	}
	var buf bytes.Buffer
	_, sha, err := bundle.Pack(manifest, []bundle.FileInput{{
		SourceID: "pi-main", Agent: "pi", RelativePath: "sessions/s1.jsonl", Path: srcFile,
	}}, &buf, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	name, err := bundle.BundleName("20261229T1200", 1, sha)
	if err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(serveRoot, "dev-1", "inbox")
	if err := os.WriteFile(filepath.Join(inbox, name), buf.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "bad.tar.gz"), []byte("corrupt"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "upload.tar.gz.part"), []byte("partial"), 0o640); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := captureRun(t, []string{"ingest", "--config", cfg, "--once", "--json"})
	if code != 0 {
		t.Fatalf("ingest exit=%d stderr=%s", code, errOut)
	}
	var sum struct {
		Scanned     int `json:"scanned"`
		Archived    int `json:"archived"`
		Duplicates  int `json:"duplicates"`
		Quarantined int `json:"quarantined"`
		Files       int `json:"files"`
		Blobs       int `json:"blobs"`
		Jobs        int `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("decode summary: %v\n%s", err, out)
	}
	if sum.Scanned != 2 || sum.Archived != 1 || sum.Quarantined != 1 || sum.Files != 1 || sum.Blobs != 1 || sum.Jobs != 1 {
		t.Fatalf("unexpected summary: %+v\n%s", sum, out)
	}
	if _, err := os.Stat(stateDB); err != nil {
		t.Fatalf("state db not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(serveRoot, "dev-1", "inbox", "upload.tar.gz.part")); err != nil {
		t.Fatalf("part file should remain ignored: %v", err)
	}

	code, out, errOut = captureRun(t, []string{"status", "--config", cfg, "--json"})
	if code != 0 {
		t.Fatalf("status exit=%d stderr=%s", code, errOut)
	}
	var status struct {
		Batches  int            `json:"batches"`
		RawFiles int            `json:"raw_files"`
		RawBlobs int            `json:"raw_blobs"`
		Jobs     int            `json:"jobs"`
		Devices  int            `json:"devices"`
		JobState map[string]int `json:"job_status"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatalf("decode status: %v\n%s", err, out)
	}
	if status.Batches != 2 || status.RawFiles != 1 || status.RawBlobs != 1 || status.Jobs != 1 || status.Devices != 1 || status.JobState["pending"] != 1 {
		t.Fatalf("unexpected status: %+v\n%s", status, out)
	}
}
