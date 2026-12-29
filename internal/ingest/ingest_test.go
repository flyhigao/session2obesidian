package ingest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type testEnv struct {
	t           *testing.T
	root        string
	configDir   string
	configPath  string
	serveRoot   string
	archiveDir  string
	quarantine  string
	workDir     string
	stateDB     string
	cfg         *Config
	st          *store.Store
	ing         *Ingester
	sourceFiles string
}

func newTestEnv(t *testing.T, extraLimits string) *testEnv {
	t.Helper()
	root := t.TempDir()
	env := &testEnv{
		t:           t,
		root:        root,
		configDir:   filepath.Join(root, "etc"),
		serveRoot:   filepath.Join(root, "dav"),
		archiveDir:  filepath.Join(root, "archive"),
		quarantine:  filepath.Join(root, "quarantine"),
		workDir:     filepath.Join(root, "work"),
		stateDB:     filepath.Join(root, "state.db"),
		sourceFiles: filepath.Join(root, "src"),
	}
	for _, d := range []string{
		env.configDir, env.serveRoot,
		filepath.Join(env.serveRoot, "dev-1", "inbox"),
		filepath.Join(env.serveRoot, "dev-2", "inbox"),
		env.sourceFiles,
	} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	env.configPath = filepath.Join(env.configDir, "s2o-server.yaml")
	limitsYAML := extraLimits
	if limitsYAML == "" {
		limitsYAML = "limits:\n  max_bundle_bytes: 33554432\n  max_unpacked_bytes: 1073741824\n  max_file_bytes: 268435456\n  max_files: 50000\n"
	}
	cfgYAML := fmt.Sprintf("schema: 1\ndevice_id: center\ndevice_name: center-server\ntimezone: Asia/Shanghai\nserve_root: %s\nstate_db: %s\narchive_dir: %s\nquarantine_dir: %s\nwork_dir: %s\n%s",
		yamlQuote(env.serveRoot), yamlQuote(env.stateDB), yamlQuote(env.archiveDir), yamlQuote(env.quarantine), yamlQuote(env.workDir), limitsYAML)
	if err := os.WriteFile(env.configPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := LoadConfig(env.configPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	st, err := store.Open(env.stateDB)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	ing, err := New(cfg, st)
	if err != nil {
		st.Close()
		t.Fatalf("ingest.New: %v", err)
	}
	env.cfg = cfg
	env.st = st
	env.ing = ing
	t.Cleanup(func() { _ = st.Close() })
	return env
}

func yamlQuote(s string) string {
	return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"`
}

func (e *testEnv) writeSource(rel, content string) (abs string, size int64, sha string) {
	e.t.Helper()
	abs = filepath.Join(e.sourceFiles, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
		e.t.Fatalf("mkdir source: %v", err)
	}
	data := []byte(content)
	if err := os.WriteFile(abs, data, 0o640); err != nil {
		e.t.Fatalf("write source: %v", err)
	}
	sum := sha256.Sum256(data)
	return abs, int64(len(data)), hex.EncodeToString(sum[:])
}

func (e *testEnv) makeBundle(deviceID, slot, runID string, files map[string]string) (bundleName, bundleSHA string, manifest bundle.Manifest) {
	e.t.Helper()
	inputs := make([]bundle.FileInput, 0, len(files))
	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, rel)
	}
	// deterministic order
	for i := 0; i < len(paths); i++ {
		for j := i + 1; j < len(paths); j++ {
			if paths[j] < paths[i] {
				paths[i], paths[j] = paths[j], paths[i]
			}
		}
	}
	for _, rel := range paths {
		abs := filepath.Join(e.sourceFiles, filepath.FromSlash(rel))
		if _, err := os.Stat(abs); os.IsNotExist(err) {
			e.writeSource(rel, files[rel])
		}
		inputs = append(inputs, bundle.FileInput{
			SourceID:     "pi-main",
			Agent:        "pi",
			RelativePath: rel,
			Path:         abs,
		})
	}
	m := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		DeviceID:      deviceID,
		DeviceName:    "device-" + deviceID,
		CapturedAt:    "2026-12-29T12:00:00+08:00",
		Slot:          slot,
		Timezone:      "Asia/Shanghai",
		FullSnapshot:  true,
		RunID:         runID,
		BundleIndex:   1,
		BundleCount:   1,
		Sources: []bundle.Source{{
			ID:       "pi-main",
			Agent:    "pi",
			RootHint: "/root/.pi/agent/sessions",
		}},
	}
	var buf bytes.Buffer
	packed, sha, err := bundle.Pack(m, inputs, &buf, bundle.DefaultLimits())
	if err != nil {
		e.t.Fatalf("bundle.Pack: %v", err)
	}
	name, err := bundle.BundleName(slot, 1, sha)
	if err != nil {
		e.t.Fatalf("bundle.BundleName: %v", err)
	}
	return name, sha, packed
}

func (e *testEnv) putBundle(deviceID, name string, data []byte) string {
	e.t.Helper()
	dst := filepath.Join(e.serveRoot, deviceID, "inbox", name)
	if err := os.WriteFile(dst, data, 0o640); err != nil {
		e.t.Fatalf("write bundle: %v", err)
	}
	return dst
}

func (e *testEnv) packToBytes(deviceID, slot, runID string, files map[string]string) (bundleName string, data []byte, sha string) {
	e.t.Helper()
	name, sha, m := e.makeBundle(deviceID, slot, runID, files)
	_ = m
	// Rebuild buffer without touching inbox.
	inputs := make([]bundle.FileInput, 0, len(files))
	for rel := range files {
		abs := filepath.Join(e.sourceFiles, filepath.FromSlash(rel))
		if _, err := os.Stat(abs); os.IsNotExist(err) {
			e.writeSource(rel, files[rel])
		}
		inputs = append(inputs, bundle.FileInput{SourceID: "pi-main", Agent: "pi", RelativePath: rel, Path: abs})
	}
	m = bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion, DeviceID: deviceID, DeviceName: "device-" + deviceID,
		CapturedAt: "2026-12-29T12:00:00+08:00", Slot: slot, Timezone: "Asia/Shanghai",
		FullSnapshot: true, RunID: runID, BundleIndex: 1, BundleCount: 1,
		Sources: []bundle.Source{{ID: "pi-main", Agent: "pi", RootHint: "/root/.pi/agent/sessions"}},
	}
	var buf bytes.Buffer
	_, gotSHA, err := bundle.Pack(m, inputs, &buf, bundle.DefaultLimits())
	if err != nil {
		e.t.Fatalf("bundle.Pack: %v", err)
	}
	gotName, err := bundle.BundleName(slot, 1, gotSHA)
	if err != nil {
		e.t.Fatalf("bundle.BundleName: %v", err)
	}
	_ = name
	return gotName, buf.Bytes(), gotSHA
}

func TestIngestDeviceNameUsesHostnameAndStaticIP(t *testing.T) {
	env := newTestEnv(t, "")
	abs, _, _ := env.writeSource("a.jsonl", "hello\n")
	manifest := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		DeviceID:      "dev-1",
		DeviceName:    "center-dev-1",
		Hostname:      "lxd-ubu2204",
		IPAddress:     "192.168.2.97",
		IPStatic:      true,
		CapturedAt:    "2026-12-29T12:00:00+08:00",
		Slot:          "20261229T1200",
		Timezone:      "Asia/Shanghai",
		FullSnapshot:  true,
		RunID:         "run-host-1",
		BundleIndex:   1,
		BundleCount:   1,
		Sources:       []bundle.Source{{ID: "pi-main", Agent: "pi", RootHint: "/root/.pi/agent/sessions"}},
	}
	var buf bytes.Buffer
	_, bsha, err := bundle.Pack(manifest, []bundle.FileInput{{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: abs}}, &buf, bundle.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	name, err := bundle.BundleName(manifest.Slot, 1, bsha)
	if err != nil {
		t.Fatal(err)
	}
	env.putBundle("dev-1", name, buf.Bytes())
	if sum, err := env.ing.Run(context.Background(), Options{}); err != nil || sum.Archived != 1 {
		t.Fatalf("Run: %+v err=%v", sum, err)
	}
	dev, err := env.st.GetDevice("dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if dev.DeviceName != "lxd-ubu2204-192.168.2.97" {
		t.Fatalf("device name=%q want lxd-ubu2204-192.168.2.97", dev.DeviceName)
	}
	if _, err := env.st.GetIngestBatch("dev-1", bsha); err != nil {
		t.Fatal(err)
	}
}

func TestConfigValidation(t *testing.T) {
	env := newTestEnv(t, "")
	if env.cfg.Schema != ConfigSchema || env.cfg.DeviceID != "center" {
		t.Fatalf("unexpected config: %+v", env.cfg)
	}
	if env.cfg.ServeRoot != env.serveRoot || env.cfg.StateDB != env.stateDB {
		t.Fatalf("paths not expanded: %+v", env.cfg)
	}
	if env.cfg.BundleLimits().MaxBundleBytes != 33554432 {
		t.Fatalf("limits not applied: %+v", env.cfg.BundleLimits())
	}

	invalid := []struct {
		name string
		yaml string
		want string
	}{
		{"schema", "schema: 2\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot), "unsupported config schema"},
		{"timezone", "schema: 1\ndevice_id: center\ntimezone: Mars/Olympus\nserve_root: " + yamlQuote(env.serveRoot), "invalid timezone"},
		{"bad-device", "schema: 1\ndevice_id: ../x\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot), "device_id"},
		{"state-inside", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\nstate_db: " + yamlQuote(filepath.Join(env.serveRoot, "state.db")), "must not be inside serve_root"},
		{"archive-inside", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\narchive_dir: " + yamlQuote(filepath.Join(env.serveRoot, "archive")), "must not be inside serve_root"},
		{"unknown-field", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\nunknown_key: 1", "unknown_key"},
		{"negative-limit", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\nlimits:\n  max_bundle_bytes: -1", "must not be negative"},
		{"same-dirs", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\narchive_dir: " + yamlQuote(env.archiveDir) + "\nwork_dir: " + yamlQuote(env.archiveDir), "must differ"},
		{"unknown-sources-field", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\nsources_roots:\n  unknown_root: x", "unknown_root"},
		{"nonempty-sources-list", "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\nsources_roots:\n  - x", "must be a mapping"},
	}
	// The documented draft format uses `sources_roots: []`; it must load as
	// an empty mapping without breaking strict unknown-field behavior.
	pEmpty := filepath.Join(t.TempDir(), "empty-sources.yaml")
	emptyBody := "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(env.serveRoot) + "\nsources_roots: []\nprojects: []\ngit: {}\n"
	if err := os.WriteFile(pEmpty, []byte(emptyBody), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyCfg, err := LoadConfig(pEmpty)
	if err != nil {
		t.Fatalf("sources_roots: [] should load: %v", err)
	}
	sr := emptyCfg.SourcesRoots
	if sr.PiRoot != "" || sr.DshHome != "" || len(sr.DshHomes) != 0 || sr.AgentDump != "" || sr.AgentDumpTimeoutSeconds != 0 {
		t.Fatalf("sources_roots: [] decoded to %+v", sr)
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "cfg.yaml")
			if err := os.WriteFile(p, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadConfig(p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig error = %v, want contains %q", err, tc.want)
			}
		})
	}

	// serve_root symlink must be rejected.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(env.serveRoot, link); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "symlink.yaml")
	body := "schema: 1\ndevice_id: center\ntimezone: Asia/Shanghai\nserve_root: " + yamlQuote(link) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink serve_root error = %v", err)
	}
}

func TestIngestArchivesAndIsIdempotent(t *testing.T) {
	env := newTestEnv(t, "")
	files := map[string]string{
		"sessions/2026/s1.jsonl": "{\"id\":\"m1\"}\n",
		"sessions/2026/s2.jsonl": "{\"id\":\"m2\"}\n",
	}
	name, sha, _ := env.makeBundle("dev-1", "20261229T1200", "run-1", files)
	// Pack the exact same manifest/files into bytes, then place in inbox.
	_, bundleBytes, gotSHA := env.packToBytes("dev-1", "20261229T1200", "run-1", files)
	if gotSHA != sha {
		t.Fatalf("pack not deterministic: %s vs %s", gotSHA, sha)
	}
	_ = name
	bundlePath := env.putBundle("dev-1", name, bundleBytes)
	partPath := filepath.Join(env.serveRoot, "dev-1", "inbox", "upload.tar.gz.part")
	if err := os.WriteFile(partPath, []byte("partial"), 0o640); err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(env.serveRoot, "dev-1", "inbox", "notes.txt")
	if err := os.WriteFile(notePath, []byte("ignore"), 0o640); err != nil {
		t.Fatal(err)
	}

	sum, err := env.ing.Run(context.Background(), Options{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if sum.Scanned != 1 || sum.Archived != 1 || sum.Duplicates != 0 || sum.Quarantined != 0 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
	if sum.Files != 2 || sum.Blobs != 2 || sum.Jobs != 1 {
		t.Fatalf("unexpected summary counts: %+v", sum)
	}
	if len(sum.Items) != 1 || sum.Items[0].Status != "archived" || sum.Items[0].BatchID == 0 {
		t.Fatalf("unexpected items: %+v", sum.Items)
	}
	if sum.Items[0].BundleSHA256 != sha {
		t.Fatalf("item sha = %s, want %s", sum.Items[0].BundleSHA256, sha)
	}
	if _, err := os.Stat(bundlePath); !os.IsNotExist(err) {
		t.Fatalf("inbox bundle should be removed, stat err=%v", err)
	}
	if _, err := os.Stat(partPath); err != nil {
		t.Fatalf("part file should be ignored and kept: %v", err)
	}
	if _, err := os.Stat(notePath); err != nil {
		t.Fatalf("non-bundle file should be ignored and kept: %v", err)
	}

	batch, err := env.st.GetIngestBatch("dev-1", sha)
	if err != nil {
		t.Fatalf("GetIngestBatch: %v", err)
	}
	if batch.Status != store.IngestStatusArchived || batch.FileCount != 2 || batch.Slot != "20261229T1200" {
		t.Fatalf("unexpected batch: %+v", batch)
	}
	if batch.ArchivePath != "bundles/dev-1/"+sha+".tar.gz" {
		t.Fatalf("archive path = %q", batch.ArchivePath)
	}
	archivedBytes, err := os.ReadFile(filepath.Join(env.archiveDir, filepath.FromSlash(batch.ArchivePath)))
	if err != nil {
		t.Fatalf("read archived bundle: %v", err)
	}
	if got := sha256.Sum256(archivedBytes); hex.EncodeToString(got[:]) != sha {
		t.Fatalf("archived bundle hash mismatch")
	}
	if batch.ManifestJSON == "" || !strings.Contains(batch.ManifestJSON, "pi-main") {
		t.Fatalf("manifest_json missing: %q", batch.ManifestJSON)
	}

	raw, err := env.st.ListRawFiles("dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2 {
		t.Fatalf("raw files = %d, want 2", len(raw))
	}
	for _, rf := range raw {
		if rf.DeviceID != "dev-1" || rf.Agent != "pi" || rf.LatestBatchID != batch.ID || rf.Size == 0 {
			t.Fatalf("unexpected raw file: %+v", rf)
		}
		blobPath := filepath.Join(env.archiveDir, "blobs", rf.SHA256[:2], rf.SHA256)
		blobBytes, err := os.ReadFile(blobPath)
		if err != nil {
			t.Fatalf("read blob %s: %v", rf.SHA256, err)
		}
		if got := sha256.Sum256(blobBytes); hex.EncodeToString(got[:]) != rf.SHA256 {
			t.Fatalf("blob hash mismatch")
		}
		info, err := os.Stat(blobPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("blob permissions = %o, want 640", info.Mode().Perm())
		}
	}
	blobs, err := env.st.ListRawBlobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(blobs) != 2 {
		t.Fatalf("blobs = %d, want 2", len(blobs))
	}
	jobs, err := env.st.ListProcessJobs(store.JobStatusPending)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].Kind != "process" || jobs[0].BatchID != batch.ID || jobs[0].DeviceID != "dev-1" {
		t.Fatalf("unexpected jobs: %+v", jobs)
	}
	dev, err := env.st.GetDevice("dev-1")
	if err != nil {
		t.Fatalf("GetDevice: %v", err)
	}
	if dev.DeviceName != "device-dev-1" || dev.LastSlot != "20261229T1200" || dev.LastBundleSHA != sha {
		t.Fatalf("unexpected device: %+v", dev)
	}

	// Re-uploading the identical bundle must be idempotent and remove inbox.
	env.putBundle("dev-1", name, bundleBytes)
	sum2, err := env.ing.Run(context.Background(), Options{})
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if sum2.Scanned != 1 || sum2.Archived != 0 || sum2.Duplicates != 1 || sum2.Quarantined != 0 || sum2.Jobs != 0 {
		t.Fatalf("unexpected duplicate summary: %+v", sum2)
	}
	if len(sum2.Items) != 1 || sum2.Items[0].Status != "duplicate" || sum2.Items[0].BatchID != batch.ID {
		t.Fatalf("unexpected duplicate items: %+v", sum2.Items)
	}
	if _, err := os.Stat(bundlePath); !os.IsNotExist(err) {
		t.Fatalf("duplicate inbox bundle should be removed")
	}
	raw2, _ := env.st.ListRawFiles("dev-1")
	jobs2, _ := env.st.ListProcessJobs("")
	batches2, _ := env.st.ListIngestBatches()
	if len(raw2) != 2 || len(jobs2) != 1 || len(batches2) != 1 {
		t.Fatalf("duplicate changed state: raw=%d jobs=%d batches=%d", len(raw2), len(jobs2), len(batches2))
	}
}

func TestIngestDedupesBlobsAndResumesPartialArchive(t *testing.T) {
	env := newTestEnv(t, "")
	// Upload one bundle and let ingest process it.
	_, b1, sha1 := env.packToBytes("dev-1", "20261229T1200", "run-1", map[string]string{
		"src/a.txt": "shared-content\n",
	})
	name1, err := bundle.BundleName("20261229T1200", 1, sha1)
	if err != nil {
		t.Fatal(err)
	}
	env.putBundle("dev-1", name1, b1)
	if _, err := env.ing.Run(context.Background(), Options{}); err != nil {
		t.Fatalf("first ingest: %v", err)
	}

	// Second bundle has same content under different relative path plus new file.
	name2, b2, sha2 := env.packToBytes("dev-1", "20261230T1200", "run-1", map[string]string{
		"src/a-copy.txt": "shared-content\n",
		"src/b.txt":      "new-content\n",
	})
	// Simulate a crash after archive/blob writes but before DB commit by
	// pre-creating the archived bundle and both blobs.
	archDir := filepath.Join(env.archiveDir, "bundles", "dev-1")
	if err := os.MkdirAll(archDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archDir, sha2+".tar.gz"), b2, 0o640); err != nil {
		t.Fatal(err)
	}
	// precreate blob for b.txt too (copyAtomic must accept matching existing files)
	srcB := filepath.Join(env.sourceFiles, "src/b.txt")
	bBytes, err := os.ReadFile(srcB)
	if err != nil {
		t.Fatal(err)
	}
	bsum := sha256.Sum256(bBytes)
	bsha := hex.EncodeToString(bsum[:])
	blobDir := filepath.Join(env.archiveDir, "blobs", bsha[:2])
	if err := os.MkdirAll(blobDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blobDir, bsha), bBytes, 0o640); err != nil {
		t.Fatal(err)
	}
	env.putBundle("dev-1", name2, b2)
	sum, err := env.ing.Run(context.Background(), Options{})
	if err != nil {
		t.Fatalf("resume ingest: %v", err)
	}
	if sum.Archived != 1 || sum.Blobs != 2 || sum.Files != 2 {
		t.Fatalf("unexpected resume summary: %+v", sum)
	}
	blobs, err := env.st.ListRawBlobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(blobs) != 2 {
		t.Fatalf("blobs = %d, want 2 (shared content deduped)", len(blobs))
	}
	raw, err := env.st.ListRawFiles("dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 3 {
		t.Fatalf("raw files = %d, want 3", len(raw))
	}
	// Device filter skips other device dirs.
	name3, b3, sha3 := env.packToBytes("dev-2", "20261229T1200", "run-2", map[string]string{"src/c.txt": "device2\n"})
	_ = sha3
	env.putBundle("dev-2", name3, b3)
	name4, b4, sha4 := env.packToBytes("dev-1", "20261231T1200", "run-1", map[string]string{"src/d.txt": "device1\n"})
	_ = sha4
	env.putBundle("dev-1", name4, b4)
	filtered, err := env.ing.Run(context.Background(), Options{DeviceID: "dev-1"})
	if err != nil {
		t.Fatalf("filtered run: %v", err)
	}
	if filtered.Scanned != 1 || filtered.Archived != 1 || filtered.Items[0].DeviceID != "dev-1" {
		t.Fatalf("unexpected filtered summary: %+v", filtered)
	}
	if _, err := os.Stat(filepath.Join(env.serveRoot, "dev-2", "inbox", name3)); err != nil {
		t.Fatalf("dev-2 bundle should remain untouched: %v", err)
	}
	rest, err := env.ing.Run(context.Background(), Options{})
	if err != nil {
		t.Fatalf("rest run: %v", err)
	}
	if rest.Scanned != 1 || rest.Archived != 1 || rest.Items[0].DeviceID != "dev-2" {
		t.Fatalf("unexpected rest summary: %+v", rest)
	}
}

func TestIngestQuarantinesBadBundles(t *testing.T) {
	validName, validBytes, _ := func() (string, []byte, string) {
		env := newTestEnv(t, "")
		n, b, s := env.packToBytes("dev-2", "20261229T1200", "run-2", map[string]string{"src/a.txt": "hello\n"})
		return n, b, s
	}()
	_ = validName

	corruptTar := func() []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		_ = tw.WriteHeader(&tar.Header{Name: "../../evil.txt", Mode: 0o644, Size: 4})
		_, _ = tw.Write([]byte("evil"))
		_ = tw.Close()
		_ = gz.Close()
		return buf.Bytes()
	}()

	t.Run("corrupt", func(t *testing.T) {
		env := newTestEnv(t, "")
		p := env.putBundle("dev-1", "bad.tar.gz", []byte("not-a-tar-gz"))
		sum, err := env.ing.Run(context.Background(), Options{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if sum.Quarantined != 1 || sum.Archived != 0 || sum.Jobs != 0 || len(sum.Items) != 1 || sum.Items[0].Status != "quarantined" {
			t.Fatalf("unexpected summary: %+v", sum)
		}
		if sum.Items[0].Error == "" || !strings.Contains(sum.Items[0].Error, "unpack") {
			t.Fatalf("unexpected error: %q", sum.Items[0].Error)
		}
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("bad bundle should move out of inbox")
		}
		batch, err := env.st.GetIngestBatch("dev-1", sum.Items[0].BundleSHA256)
		if err != nil {
			t.Fatalf("GetIngestBatch: %v", err)
		}
		if batch.Status != store.IngestStatusQuarantined || batch.Error == "" {
			t.Fatalf("unexpected batch: %+v", batch)
		}
		if _, err := os.Stat(filepath.Join(env.quarantine, filepath.FromSlash(batch.ArchivePath))); err != nil {
			t.Fatalf("quarantine file missing: %v", err)
		}
		if raw, _ := env.st.ListRawFiles(""); len(raw) != 0 {
			t.Fatalf("bad bundle wrote raw files: %d", len(raw))
		}
		if jobs, _ := env.st.ListProcessJobs(""); len(jobs) != 0 {
			t.Fatalf("bad bundle wrote jobs: %d", len(jobs))
		}
	})

	t.Run("device-mismatch", func(t *testing.T) {
		env := newTestEnv(t, "")
		env.putBundle("dev-1", validName, validBytes)
		sum, err := env.ing.Run(context.Background(), Options{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if sum.Quarantined != 1 || !strings.Contains(sum.Items[0].Error, "device_id") {
			t.Fatalf("unexpected summary: %+v", sum)
		}
	})

	t.Run("traversal", func(t *testing.T) {
		env := newTestEnv(t, "")
		env.putBundle("dev-1", "traversal.tar.gz", corruptTar)
		sum, err := env.ing.Run(context.Background(), Options{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if sum.Quarantined != 1 {
			t.Fatalf("unexpected summary: %+v", sum)
		}
		if _, err := os.Stat(filepath.Join(env.root, "evil.txt")); !os.IsNotExist(err) {
			t.Fatalf("path traversal escaped archive dir")
		}
	})

	t.Run("oversize", func(t *testing.T) {
		env := newTestEnv(t, "limits:\n  max_bundle_bytes: 100\n")
		env.putBundle("dev-2", validName, validBytes)
		sum, err := env.ing.Run(context.Background(), Options{})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if sum.Quarantined != 1 || !strings.Contains(sum.Items[0].Error, "exceeds max_bundle_bytes") {
			t.Fatalf("unexpected summary: %+v", sum)
		}
		if _, err := os.Stat(filepath.Join(env.serveRoot, "dev-2", "inbox", validName)); !os.IsNotExist(err) {
			t.Fatalf("oversize bundle should move out of inbox")
		}
	})

	t.Run("archive-failure-keeps-inbox", func(t *testing.T) {
		env := newTestEnv(t, "")
		name, data, _ := env.packToBytes("dev-1", "20261229T1200", "run-1", map[string]string{"src/a.txt": "hello\n"})
		p := env.putBundle("dev-1", name, data)
		// Replace archive/bundles with a regular file so archive copy fails.
		bundlesDir := filepath.Join(env.archiveDir, "bundles")
		if err := os.RemoveAll(bundlesDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bundlesDir, []byte("blocker"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := env.ing.Run(context.Background(), Options{}); err == nil {
			t.Fatalf("Run succeeded despite archive failure")
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("inbox bundle must stay when archive fails: %v", err)
		}
		if raw, _ := env.st.ListRawFiles(""); len(raw) != 0 {
			t.Fatalf("archive failure wrote raw files")
		}
		if jobs, _ := env.st.ListProcessJobs(""); len(jobs) != 0 {
			t.Fatalf("archive failure wrote jobs")
		}
	})
}
