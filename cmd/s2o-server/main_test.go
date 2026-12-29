package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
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
