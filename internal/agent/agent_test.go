package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/hostinfo"
)

type fakeWebDAV struct {
	mu                sync.Mutex
	basePath          string
	username          string
	token             string
	files             map[string][]byte
	parts             map[string][]byte
	requests          int
	putCount          int
	moveCount         int
	failPutRemaining  int
	failMoveRemaining int
	handlerErrors     []string
}

func newFakeWebDAV(t *testing.T) (*fakeWebDAV, *httptest.Server) {
	t.Helper()
	f := &fakeWebDAV{
		basePath: "/dav/dev-1/inbox/",
		username: "dev-1",
		token:    "secret-token",
		files:    map[string][]byte{},
		parts:    map[string][]byte{},
	}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeWebDAV) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	user, pass, ok := r.BasicAuth()
	if !ok || user != f.username || pass != f.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !strings.HasPrefix(r.URL.Path, f.basePath) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, f.basePath)
	if name == "" || strings.Contains(name, "/") {
		http.Error(w, "bad name", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if !strings.HasSuffix(name, ".part") {
			http.Error(w, "PUT must target .part", http.StatusBadRequest)
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.putCount++
		if f.failPutRemaining > 0 {
			f.failPutRemaining--
			http.Error(w, "injected PUT failure", http.StatusInternalServerError)
			return
		}
		f.parts[name] = data
		w.WriteHeader(http.StatusCreated)
	case "MOVE":
		if !strings.HasSuffix(name, ".part") {
			http.Error(w, "MOVE must target .part", http.StatusBadRequest)
			return
		}
		finalName := strings.TrimSuffix(name, ".part")
		if !strings.HasSuffix(finalName, ".tar.gz") {
			http.Error(w, "bad final name", http.StatusBadRequest)
			return
		}
		dest, err := url.Parse(r.Header.Get("Destination"))
		if err != nil || dest.Path != f.basePath+finalName {
			f.handlerErrors = append(f.handlerErrors, fmt.Sprintf("bad Destination %q", r.Header.Get("Destination")))
			http.Error(w, "bad destination", http.StatusBadRequest)
			return
		}
		f.moveCount++
		if f.failMoveRemaining > 0 {
			f.failMoveRemaining--
			http.Error(w, "injected MOVE failure", http.StatusInternalServerError)
			return
		}
		data, ok := f.parts[name]
		if !ok {
			http.Error(w, "missing part", http.StatusNotFound)
			return
		}
		delete(f.parts, name)
		f.files[finalName] = data
		w.WriteHeader(http.StatusCreated)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (f *fakeWebDAV) snapshot() (files map[string][]byte, putCount, moveCount int, parts int, errs []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	files = make(map[string][]byte, len(f.files))
	for k, v := range f.files {
		files[k] = append([]byte(nil), v...)
	}
	return files, f.putCount, f.moveCount, len(f.parts), append([]string(nil), f.handlerErrors...)
}

func writeSourceFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func testAgent(t *testing.T, cfg *Config, srv *httptest.Server, token string) *Agent {
	t.Helper()
	a := New(cfg, token)
	a.Uploader.Client = srv.Client()
	a.Uploader.RetryDelay = time.Millisecond
	return a
}

func runAt(t *testing.T, a *Agent, year int, month time.Month, day, hour, minute int, opts RunOptions) (RunSummary, error) {
	t.Helper()
	if a.Config.Location == nil {
		t.Fatalf("agent config location is nil")
	}
	opts.Now = time.Date(year, month, day, hour, minute, 0, 0, a.Config.Location)
	return a.Run(context.Background(), opts)
}

func unpackBundle(t *testing.T, data []byte) bundle.Unpacked {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "unpacked")
	u, err := bundle.UnpackSafe(bytes.NewReader(data), dst, bundle.Limits{})
	if err != nil {
		t.Fatalf("UnpackSafe: %v", err)
	}
	return u
}

func TestRunFullThenIncrementalAndSkip(t *testing.T) {
	root := t.TempDir()
	fileA := writeSourceFile(t, root, "project/a.jsonl", "one\n")
	fake, srv := newFakeWebDAV(t)
	cfg := loadTestConfig(t, root, srv.URL+"/dav/dev-1/inbox/", testConfigOptions{})
	a := testAgent(t, cfg, srv, "secret-token")

	sum, err := runAt(t, a, 2026, 12, 29, 12, 5, RunOptions{})
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if sum.Status != "uploaded" || sum.Mode != "full" || !sum.FullSnapshot {
		t.Fatalf("first summary = %+v", sum)
	}
	if sum.Slot != "20261229T1200" || !strings.HasPrefix(sum.RunID, "20261229T1200-") {
		t.Fatalf("slot/runID = %q %q", sum.Slot, sum.RunID)
	}
	if sum.ScannedFiles != 1 || sum.ChangedFiles != 1 || sum.UploadedFiles != 1 || sum.PendingBundles != 0 {
		t.Fatalf("first counts = %+v", sum)
	}
	if len(sum.UploadedBundles) != 1 || sum.UploadedBundles[0].Index != 1 || sum.UploadedBundles[0].Count != 1 {
		t.Fatalf("uploaded bundles = %+v", sum.UploadedBundles)
	}
	files, putCount, _, partCount, handlerErrs := fake.snapshot()
	if len(files) != 1 || putCount != 1 || partCount != 0 || len(handlerErrs) != 0 {
		t.Fatalf("server state files=%d put=%d parts=%d errs=%v", len(files), putCount, partCount, handlerErrs)
	}
	for name, data := range files {
		u := unpackBundle(t, data)
		if !u.Manifest.FullSnapshot || u.Manifest.BundleIndex != 1 || u.Manifest.BundleCount != 1 {
			t.Fatalf("first manifest = %+v for %s", u.Manifest, name)
		}
		host := hostinfo.Detect()
		if u.Manifest.Hostname != host.Hostname || u.Manifest.IPAddress != host.IPAddress || u.Manifest.IPStatic != host.IPStatic {
			t.Fatalf("manifest host identity = hostname:%q ip:%q static:%v, want hostname:%q ip:%q static:%v",
				u.Manifest.Hostname, u.Manifest.IPAddress, u.Manifest.IPStatic, host.Hostname, host.IPAddress, host.IPStatic)
		}
		if len(u.Manifest.Files) != 1 || u.Manifest.Files[0].RelativePath != "project/a.jsonl" {
			t.Fatalf("first manifest files = %+v", u.Manifest.Files)
		}
		got, err := os.ReadFile(filepath.Join(u.Dir, "files", "pi-main", "project", "a.jsonl"))
		if err != nil || string(got) != "one\n" {
			t.Fatalf("first bundle content = %q, err=%v", got, err)
		}
	}
	st, warn, err := LoadState(cfg.StateFile, cfg.DeviceID)
	if err != nil || warn != "" {
		t.Fatalf("LoadState: %v warn=%q", err, warn)
	}
	if !st.FullSnapshotDone || st.LastMode != "full" || st.LastCheckedSlot != "20261229T1200" {
		t.Fatalf("state after full = %+v", st)
	}
	cursor, ok := st.cursorFor("pi-main", "project/a.jsonl")
	if !ok || cursor.SHA256 != sha256Hex("one\n") || cursor.Mode != "full" {
		t.Fatalf("cursor = %+v ok=%v", cursor, ok)
	}
	if entries, err := os.ReadDir(cfg.CacheDir); err != nil || len(entries) != 0 {
		t.Fatalf("cache entries = %v err=%v", entries, err)
	}

	// Next slot: modify one file and add one file -> incremental.
	if err := os.WriteFile(fileA, []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSourceFile(t, root, "project/b.jsonl", "bee\n")
	sum, err = runAt(t, a, 2026, 12, 30, 0, 5, RunOptions{})
	if err != nil {
		t.Fatalf("incremental run: %v", err)
	}
	if sum.Status != "uploaded" || sum.Mode != "incremental" || sum.FullSnapshot {
		t.Fatalf("incremental summary = %+v", sum)
	}
	if sum.ScannedFiles != 2 || sum.ChangedFiles != 2 || sum.UploadedFiles != 2 {
		t.Fatalf("incremental counts = %+v", sum)
	}
	files, _, _, _, _ = fake.snapshot()
	if len(files) != 2 {
		t.Fatalf("server files = %d, want 2", len(files))
	}
	var incrementalName string
	for name := range files {
		if strings.HasPrefix(name, "20261230T0000-") {
			incrementalName = name
		}
	}
	if incrementalName == "" {
		t.Fatalf("missing incremental bundle: %v", sortedKeys(files))
	}
	u := unpackBundle(t, files[incrementalName])
	if u.Manifest.FullSnapshot || u.Manifest.BundleCount != 1 || len(u.Manifest.Files) != 2 {
		t.Fatalf("incremental manifest = %+v", u.Manifest)
	}

	// Same slot again: slot already checked, no new upload.
	sum, err = runAt(t, a, 2026, 12, 30, 0, 10, RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != "skipped" || sum.SkippedReason != "slot already checked" {
		t.Fatalf("same-slot summary = %+v", sum)
	}
	files, _, _, _, _ = fake.snapshot()
	if len(files) != 2 {
		t.Fatalf("same-slot uploaded unexpectedly: %d", len(files))
	}

	// New slot with no changes: scan, then skip.
	sum, err = runAt(t, a, 2026, 12, 30, 12, 5, RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != "skipped" || sum.SkippedReason != "no files to upload" || sum.ChangedFiles != 0 || sum.ScannedFiles != 2 {
		t.Fatalf("no-change summary = %+v", sum)
	}
	files, _, _, _, _ = fake.snapshot()
	if len(files) != 2 {
		t.Fatalf("no-change uploaded unexpectedly: %d", len(files))
	}

	// Touch only mtime: content hash is unchanged, so still no upload.
	future := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(fileA, future, future); err != nil {
		t.Fatal(err)
	}
	sum, err = runAt(t, a, 2027, 1, 1, 0, 5, RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != "skipped" || sum.ChangedFiles != 0 {
		t.Fatalf("touch-only summary = %+v", sum)
	}

	// Force uploads an incremental bundle in the same slot.
	if err := os.WriteFile(fileA, []byte("three\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err = runAt(t, a, 2027, 1, 1, 0, 10, RunOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != "uploaded" || sum.Mode != "incremental" || sum.UploadedFiles != 1 || sum.ChangedFiles != 1 {
		t.Fatalf("force summary = %+v", sum)
	}
	files, _, _, _, _ = fake.snapshot()
	if len(files) != 3 {
		t.Fatalf("server files after force = %d", len(files))
	}
}

func TestDryRunDoesNotWriteOrUpload(t *testing.T) {
	root := t.TempDir()
	writeSourceFile(t, root, "a.jsonl", "hello\n")
	fake, srv := newFakeWebDAV(t)
	cfg := loadTestConfig(t, root, srv.URL+"/dav/dev-1/inbox/", testConfigOptions{})
	a := New(cfg, "")
	sum, err := runAt(t, a, 2026, 12, 29, 12, 5, RunOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if sum.Status != "dry_run" || !sum.DryRun || sum.Mode != "full" || !sum.FullSnapshot {
		t.Fatalf("dry-run summary = %+v", sum)
	}
	if sum.ScannedFiles != 1 || sum.ChangedFiles != 1 || sum.UploadedFiles != 0 {
		t.Fatalf("dry-run counts = %+v", sum)
	}
	if _, err := os.Lstat(cfg.StateFile); !os.IsNotExist(err) {
		t.Fatalf("dry-run created state file: %v", err)
	}
	if _, err := os.Lstat(cfg.CacheDir); !os.IsNotExist(err) {
		t.Fatalf("dry-run created cache dir: %v", err)
	}
	files, putCount, moveCount, _, _ := fake.snapshot()
	if len(files) != 0 || putCount != 0 || moveCount != 0 {
		t.Fatalf("dry-run uploaded: files=%d put=%d move=%d", len(files), putCount, moveCount)
	}
}

func TestAuthFailureKeepsPendingBundleAndRetries(t *testing.T) {
	root := t.TempDir()
	writeSourceFile(t, root, "a.jsonl", "hello\n")
	fake, srv := newFakeWebDAV(t)
	cfg := loadTestConfig(t, root, srv.URL+"/dav/dev-1/inbox/", testConfigOptions{})
	a := testAgent(t, cfg, srv, "wrong-token")
	sum, err := runAt(t, a, 2026, 12, 29, 12, 5, RunOptions{})
	if err == nil || !IsAuthError(err) {
		t.Fatalf("expected auth error, got %v", err)
	}
	if sum.PendingBundles != 1 {
		t.Fatalf("pending in summary = %d", sum.PendingBundles)
	}
	fake.mu.Lock()
	authRequests := fake.requests
	fake.mu.Unlock()
	_, putCount, moveCount, _, _ := fake.snapshot()
	if authRequests != 1 || putCount != 0 || moveCount != 0 {
		t.Fatalf("auth failure retried or moved: requests=%d put=%d move=%d", authRequests, putCount, moveCount)
	}
	st, _, err := LoadState(cfg.StateFile, cfg.DeviceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 1 || st.FullSnapshotDone || st.LastCheckedSlot != "" {
		t.Fatalf("state after auth failure = %+v", st)
	}
	if _, ok := st.cursorFor("pi-main", "a.jsonl"); ok {
		t.Fatal("cursor advanced after failed upload")
	}
	p := st.Pending[0]
	data, err := os.ReadFile(p.BundlePath)
	if err != nil {
		t.Fatalf("cached bundle missing: %v", err)
	}
	sumBytes := sha256.Sum256(data)
	if hex.EncodeToString(sumBytes[:]) != p.BundleSHA256 {
		t.Fatalf("cached bundle hash mismatch")
	}
	if entries, err := os.ReadDir(cfg.CacheDir); err != nil || len(entries) != 1 {
		t.Fatalf("cache entries = %v err=%v", entries, err)
	}

	// Fix credentials and retry the same cached bundle.
	a.Uploader.Token = "secret-token"
	sum, err = runAt(t, a, 2026, 12, 29, 12, 6, RunOptions{})
	if err != nil {
		t.Fatalf("retry pending: %v", err)
	}
	if sum.Status != "uploaded" || sum.UploadedFiles != 1 || sum.PendingBundles != 0 {
		t.Fatalf("retry summary = %+v", sum)
	}
	files, putCount, moveCount, parts, errs := fake.snapshot()
	if len(files) != 1 || parts != 0 || len(errs) != 0 || moveCount != 1 {
		t.Fatalf("after retry files=%d parts=%d errs=%v move=%d put=%d", len(files), parts, errs, moveCount, putCount)
	}
	st, _, err = LoadState(cfg.StateFile, cfg.DeviceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 0 || !st.FullSnapshotDone || st.LastCheckedSlot != "20261229T1200" {
		t.Fatalf("state after retry = %+v", st)
	}
	if _, ok := st.cursorFor("pi-main", "a.jsonl"); !ok {
		t.Fatal("cursor not committed after retry upload")
	}
	if entries, err := os.ReadDir(cfg.CacheDir); err != nil || len(entries) != 0 {
		t.Fatalf("cache entries after retry = %v err=%v", entries, err)
	}
}

func TestUploadRetriesTransientPUTAndMOVE(t *testing.T) {
	root := t.TempDir()
	writeSourceFile(t, root, "a.jsonl", "hello\n")
	fake, srv := newFakeWebDAV(t)
	fake.failPutRemaining = 1
	fake.failMoveRemaining = 1
	cfg := loadTestConfig(t, root, srv.URL+"/dav/dev-1/inbox/", testConfigOptions{})
	a := testAgent(t, cfg, srv, "secret-token")
	sum, err := runAt(t, a, 2026, 12, 29, 12, 5, RunOptions{})
	if err != nil {
		t.Fatalf("retry run: %v", err)
	}
	if sum.Status != "uploaded" || sum.UploadedFiles != 1 {
		t.Fatalf("retry summary = %+v", sum)
	}
	files, putCount, moveCount, parts, errs := fake.snapshot()
	if len(files) != 1 || putCount != 3 || moveCount != 2 || parts != 0 || len(errs) != 0 {
		t.Fatalf("counts files=%d put=%d move=%d parts=%d errs=%v", len(files), putCount, moveCount, parts, errs)
	}
}

func TestMultiBundleSplitting(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 3; i++ {
		data := make([]byte, 3000)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(root, fmt.Sprintf("file-%d.jsonl", i))
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fake, srv := newFakeWebDAV(t)
	cfg := loadTestConfig(t, root, srv.URL+"/dav/dev-1/inbox/", testConfigOptions{maxBundleBytes: 6000})
	a := testAgent(t, cfg, srv, "secret-token")
	sum, err := runAt(t, a, 2026, 12, 29, 12, 5, RunOptions{})
	if err != nil {
		t.Fatalf("multi-bundle run: %v", err)
	}
	if sum.Status != "uploaded" || sum.Mode != "full" || sum.UploadedFiles != 3 || sum.PendingBundles != 0 {
		t.Fatalf("multi-bundle summary = %+v", sum)
	}
	if len(sum.UploadedBundles) < 2 {
		t.Fatalf("expected at least 2 bundles, got %d", len(sum.UploadedBundles))
	}
	files, _, _, parts, errs := fake.snapshot()
	if len(files) != len(sum.UploadedBundles) || parts != 0 || len(errs) != 0 {
		t.Fatalf("server files=%d bundles=%d parts=%d errs=%v", len(files), len(sum.UploadedBundles), parts, errs)
	}
	seenPaths := map[string]bool{}
	totalFiles := 0
	for i, b := range sum.UploadedBundles {
		if b.Index != i+1 || b.Count != len(sum.UploadedBundles) {
			t.Fatalf("bundle summary order/index = %+v", b)
		}
		wantName, err := bundle.BundleName(sum.Slot, b.Index, b.SHA256)
		if err != nil || wantName != b.Name {
			t.Fatalf("bundle name = %q want %q err=%v", b.Name, wantName, err)
		}
		data, ok := files[b.Name]
		if !ok {
			t.Fatalf("missing uploaded bundle %s", b.Name)
		}
		if int64(len(data)) > cfg.MaxBundleBytes {
			t.Fatalf("bundle %s size %d exceeds max %d", b.Name, len(data), cfg.MaxBundleBytes)
		}
		u := unpackBundle(t, data)
		if !u.Manifest.FullSnapshot || u.Manifest.BundleIndex != b.Index || u.Manifest.BundleCount != b.Count {
			t.Fatalf("manifest index/count = %+v", u.Manifest)
		}
		if len(u.Manifest.Files) != b.Files {
			t.Fatalf("manifest files = %d summary files = %d", len(u.Manifest.Files), b.Files)
		}
		totalFiles += len(u.Manifest.Files)
		for _, fe := range u.Manifest.Files {
			seenPaths[fe.SourceID+"/"+fe.RelativePath] = true
		}
	}
	if totalFiles != 3 || len(seenPaths) != 3 {
		t.Fatalf("total files=%d seen=%v", totalFiles, seenPaths)
	}
	st, _, err := LoadState(cfg.StateFile, cfg.DeviceID)
	if err != nil {
		t.Fatal(err)
	}
	if !st.FullSnapshotDone || len(st.Pending) != 0 || len(st.Files["pi-main"]) != 3 {
		t.Fatalf("state after multi-bundle = %+v", st)
	}
}

func TestOversizeSingleFileFailsCleanly(t *testing.T) {
	root := t.TempDir()
	data := make([]byte, 5000)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "big.jsonl"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	fake, srv := newFakeWebDAV(t)
	cfg := loadTestConfig(t, root, srv.URL+"/dav/dev-1/inbox/", testConfigOptions{maxBundleBytes: 1500})
	a := testAgent(t, cfg, srv, "secret-token")
	_, err := runAt(t, a, 2026, 12, 29, 12, 5, RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "alone exceeds max bundle size") {
		t.Fatalf("expected oversized file error, got %v", err)
	}
	files, putCount, _, _, _ := fake.snapshot()
	if len(files) != 0 || putCount != 0 {
		t.Fatalf("oversize run uploaded: files=%d put=%d", len(files), putCount)
	}
	if _, err := os.Lstat(cfg.StateFile); !os.IsNotExist(err) {
		t.Fatalf("oversize run wrote state: %v", err)
	}
	if entries, err := os.ReadDir(cfg.CacheDir); err != nil || len(entries) != 0 {
		t.Fatalf("cache entries = %v err=%v", entries, err)
	}
}

func TestScanSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	writeSourceFile(t, root, "ok.jsonl", "ok\n")
	outside := writeSourceFile(t, t.TempDir(), "secret.jsonl", "secret\n")
	link := filepath.Join(root, "link.jsonl")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	cfg := &Config{
		DeviceID: "dev-1",
		Timezone: "Asia/Shanghai",
		Sources:  []SourceConfig{{ID: "pi-main", Agent: "pi", Root: root}},
	}
	res, err := ScanSources(cfg.Sources, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 || res.Files[0].RelativePath != "ok.jsonl" {
		t.Fatalf("scanned files = %+v", res.Files)
	}
	if res.Stats.SkippedSymlinks != 1 || len(res.Stats.Warnings) == 0 {
		t.Fatalf("stats = %+v", res.Stats)
	}
}

func TestStateCorruptMismatchAndRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	st, warn, err := LoadState(path, "dev-1")
	if err != nil || warn != "" || st.DeviceID != "dev-1" || st.FullSnapshotDone {
		t.Fatalf("fresh state = %+v warn=%q err=%v", st, warn, err)
	}
	st.FullSnapshotDone = true
	st.Files["pi-main"] = map[string]FileCursor{
		"a.jsonl": {FileIdentity: FileIdentity{SourceID: "pi-main", RelativePath: "a.jsonl", Size: 1, SHA256: "aa"}},
	}
	if err := SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	loaded, warn, err := LoadState(path, "dev-1")
	if err != nil || warn != "" || !loaded.FullSnapshotDone || loaded.Files["pi-main"]["a.jsonl"].SHA256 != "aa" {
		t.Fatalf("roundtrip = %+v warn=%q err=%v", loaded, warn, err)
	}
	if _, _, err := LoadState(path, "dev-2"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected device mismatch error, got %v", err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, warn, err := LoadState(path, "dev-1")
	if err != nil || warn == "" || !strings.Contains(warn, "corrupt") || recovered.DeviceID != "dev-1" {
		t.Fatalf("corrupt recovery = %+v warn=%q err=%v", recovered, warn, err)
	}
	if matches, _ := filepath.Glob(path + ".corrupt-*"); len(matches) != 1 {
		t.Fatalf("corrupt backup files = %v", matches)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":9,"device_id":"dev-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadState(path, "dev-1"); err == nil || !strings.Contains(err.Error(), "unsupported state schema_version") {
		t.Fatalf("expected schema error, got %v", err)
	}
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
