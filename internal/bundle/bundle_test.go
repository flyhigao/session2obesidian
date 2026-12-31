package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validManifest() Manifest {
	return Manifest{
		SchemaVersion: SchemaVersion,
		DeviceID:      "dev-1",
		DeviceName:    "laptop",
		CapturedAt:    "2026-12-29T12:00:05+08:00",
		Slot:          "20261229T1200",
		Timezone:      "Asia/Shanghai",
		FullSnapshot:  false,
		RunID:         "20261229T1200-run1",
		BundleIndex:   1,
		BundleCount:   1,
		Sources: []Source{
			{ID: "pi-main", Agent: "pi", RootHint: "~/.pi/agent/sessions"},
		},
	}
}

func TestPackUnpackRoundTrip(t *testing.T) {
	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.jsonl")
	fileB := filepath.Join(dir, "nested", "b.jsonl")
	if err := os.MkdirAll(filepath.Dir(fileB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, []byte("{\"type\":\"session\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inputs := []FileInput{
		{SourceID: "pi-main", Agent: "pi", RelativePath: "project/a.jsonl", Path: fileA},
		{SourceID: "pi-main", Agent: "pi", RelativePath: "project/deep/b.jsonl", Path: fileB},
	}
	var buf bytes.Buffer
	manifest, sum, err := Pack(validManifest(), inputs, &buf, Limits{})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(sum) != 64 {
		t.Fatalf("bundle sha length = %d", len(sum))
	}
	if len(manifest.Files) != 2 {
		t.Fatalf("manifest files = %d", len(manifest.Files))
	}
	name, err := BundleName(manifest.Slot, 1, sum)
	if err != nil {
		t.Fatalf("BundleName: %v", err)
	}
	if name != "20261229T1200-001-"+sum[:16]+".tar.gz" {
		t.Fatalf("unexpected bundle name %q", name)
	}

	dst := filepath.Join(dir, "out")
	unpacked, err := UnpackSafe(bytes.NewReader(buf.Bytes()), dst, Limits{})
	if err != nil {
		t.Fatalf("UnpackSafe: %v", err)
	}
	if unpacked.Manifest.DeviceID != "dev-1" || len(unpacked.Files) != 2 {
		t.Fatalf("unexpected unpacked manifest: %+v", unpacked.Manifest)
	}
	got, err := os.ReadFile(filepath.Join(dst, "files", "pi-main", "project", "deep", "b.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second\n" {
		t.Fatalf("content = %q", got)
	}
	// Deterministic output for the same inputs.
	var buf2 bytes.Buffer
	_, sum2, err := Pack(validManifest(), inputs, &buf2, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if sum2 != sum {
		t.Fatalf("bundle not deterministic: %s != %s", sum2, sum)
	}
}

func TestSlotAndBundleName(t *testing.T) {
	for _, slot := range []string{"20261229T0000", "20261229T0300", "20261229T1200", "20261229T1500", "20261229T2100"} {
		if _, err := SlotStart(slot); err != nil {
			t.Errorf("SlotStart(%q): %v", slot, err)
		}
	}
	for _, slot := range []string{"20261229T0012", "20261229T0100", "20261229T0200", "20261229T1300", "2026-12-29T12:00", "20261229T2400", "bad"} {
		if _, err := SlotStart(slot); err == nil {
			t.Errorf("SlotStart(%q) accepted invalid slot", slot)
		}
	}
	if _, err := BundleName("20261229T1200", 1, "ABC"); err == nil {
		t.Error("BundleName accepted short sha")
	}
	if _, err := BundleName("bad", 1, strings.Repeat("a", 64)); err == nil {
		t.Error("BundleName accepted bad slot")
	}
	if _, err := BundleName("20261229T1200", 0, strings.Repeat("a", 64)); err == nil {
		t.Error("BundleName accepted zero index")
	}
}

func TestValidateManifestRejectsInvalid(t *testing.T) {
	base := validManifest()
	base.Files = []FileEntry{{
		Path: "files/pi-main/a.jsonl", SourceID: "pi-main", Agent: "pi",
		RelativePath: "a.jsonl", Size: 1, SHA256: strings.Repeat("a", 64),
	}}
	cases := map[string]func(*Manifest){
		"schema":         func(m *Manifest) { m.SchemaVersion = 2 },
		"device id":      func(m *Manifest) { m.DeviceID = "../dev" },
		"slot":           func(m *Manifest) { m.Slot = "20261229T1300" },
		"captured_at":    func(m *Manifest) { m.CapturedAt = "yesterday" },
		"timezone":       func(m *Manifest) { m.Timezone = "Not/AZone" },
		"no files":       func(m *Manifest) { m.Files = nil },
		"unknown source": func(m *Manifest) { m.Files[0].SourceID = "missing" },
		"agent mismatch": func(m *Manifest) { m.Files[0].Agent = "dsh" },
		"traversal": func(m *Manifest) {
			m.Files[0].RelativePath = "../a.jsonl"
			m.Files[0].Path = "files/pi-main/../a.jsonl"
		},
		"absolute":  func(m *Manifest) { m.Files[0].RelativePath = "/a.jsonl" },
		"backslash": func(m *Manifest) { m.Files[0].RelativePath = `dir\a.jsonl` },
		"bad path":  func(m *Manifest) { m.Files[0].Path = "files/pi-main/b.jsonl" },
		"bad sha":   func(m *Manifest) { m.Files[0].SHA256 = "xyz" },
		"duplicate": func(m *Manifest) {
			m.Files = append(m.Files, m.Files[0])
		},
		"size limit": func(m *Manifest) { m.Files[0].Size = 2 << 30 },
		"run id":     func(m *Manifest) { m.RunID = "../bad" },
		"bad ip":     func(m *Manifest) { m.IPAddress = "not-an-ip" },
		"ipv6":       func(m *Manifest) { m.IPAddress = "2001:db8::1" },
		"static empty ip": func(m *Manifest) {
			m.IPAddress = ""
			m.IPStatic = true
		},
		"index": func(m *Manifest) { m.BundleIndex = 2; m.BundleCount = 1 },
		"count": func(m *Manifest) { m.BundleCount = 0; m.BundleIndex = 0 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m := base
			m.Files = append([]FileEntry(nil), base.Files...)
			m.Sources = append([]Source(nil), base.Sources...)
			mutate(&m)
			if err := ValidateManifest(&m, Limits{}); err == nil {
				t.Fatalf("ValidateManifest accepted invalid case %q: %+v", name, m)
			}
		})
	}
}

func TestDisplayDeviceName(t *testing.T) {
	cases := []struct {
		name string
		m    Manifest
		want string
	}{
		{name: "legacy device name", m: Manifest{DeviceID: "dev-1", DeviceName: "laptop"}, want: "laptop"},
		{name: "hostname dhcp", m: Manifest{DeviceID: "dev-1", Hostname: "laptop", IPAddress: "10.0.0.8"}, want: "laptop-10.0.0"},
		{name: "hostname dhcp private", m: Manifest{DeviceID: "dev-1", Hostname: "laptop", IPAddress: "192.168.2.50"}, want: "laptop-192.168.2"},
		{name: "hostname static", m: Manifest{DeviceID: "dev-1", Hostname: "lxd-ubu2204", IPAddress: "192.168.2.97", IPStatic: true}, want: "lxd-ubu2204-192.168.2.97"},
		{name: "hostname overrides device name", m: Manifest{DeviceID: "dev-1", DeviceName: "center-dev-1", Hostname: "lxd-ubu2204", IPAddress: "192.168.2.97", IPStatic: true}, want: "lxd-ubu2204-192.168.2.97"},
		{name: "already suffixed", m: Manifest{DeviceID: "dev-1", Hostname: "host-10.0.0.5", IPAddress: "10.0.0.5", IPStatic: true}, want: "host-10.0.0.5"},
		{name: "device id fallback", m: Manifest{DeviceID: "dev-1"}, want: "dev-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DisplayDeviceName(&tc.m); got != tc.want {
				t.Fatalf("DisplayDeviceName()=%q want %q", got, tc.want)
			}
		})
	}
	if got := DisplayDeviceName(nil); got != "" {
		t.Fatalf("DisplayDeviceName(nil)=%q", got)
	}
}

func TestPackRejectsBadInputs(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(regular, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		inputs []FileInput
		limits Limits
	}{
		{"symlink", []FileInput{{SourceID: "pi-main", Agent: "pi", RelativePath: "link.jsonl", Path: link}}, Limits{}},
		{"duplicate", []FileInput{
			{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: regular},
			{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: regular},
		}, Limits{}},
		{"bad rel", []FileInput{{SourceID: "pi-main", Agent: "pi", RelativePath: "../a.jsonl", Path: regular}}, Limits{}},
		{"unknown source", []FileInput{{SourceID: "other", Agent: "pi", RelativePath: "a.jsonl", Path: regular}}, Limits{}},
		{"file too large", []FileInput{{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: regular}}, Limits{MaxFileBytes: 2}},
		{"total too large", []FileInput{
			{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: regular},
			{SourceID: "pi-main", Agent: "pi", RelativePath: "b.jsonl", Path: regular},
		}, Limits{MaxUnpackedBytes: 5}},
		{"too many files", []FileInput{{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: regular}}, Limits{MaxFiles: 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limits := tc.limits.WithDefaults()
			if tc.name == "too many files" {
				limits.MaxFiles = 0 // WithDefaults would replace 0; test with explicit below
				// Use a valid bundle then a stricter Unpack limit in the separate test.
				return
			}
			var buf bytes.Buffer
			if _, _, err := Pack(validManifest(), tc.inputs, &buf, limits); err == nil {
				t.Fatalf("Pack accepted %s", tc.name)
			}
		})
	}
	// Explicit MaxFiles=0 cannot be represented after WithDefaults; verify max limit with 2 files and limit 1.
	var buf bytes.Buffer
	inputs := []FileInput{
		{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: regular},
		{SourceID: "pi-main", Agent: "pi", RelativePath: "b.jsonl", Path: regular},
	}
	if _, _, err := Pack(validManifest(), inputs, &buf, Limits{MaxFiles: 1}); err == nil {
		t.Fatal("Pack accepted too many files")
	}
}

type tarEntry struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o644,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
			ModTime:  time.Unix(0, 0).UTC(),
			Format:   tar.FormatPAX,
		}
		if tf != tar.TypeReg && tf != tar.TypeRegA {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func manifestJSON(t *testing.T, m Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUnpackRejectsUnsafeArchiveEntries(t *testing.T) {
	m := validManifest()
	m.Files = []FileEntry{{
		Path: "files/pi-main/a.jsonl", SourceID: "pi-main", Agent: "pi",
		RelativePath: "a.jsonl", Size: 1, SHA256: sha256Hex([]byte("x")),
	}}
	mj := manifestJSON(t, m)
	cases := map[string][]tarEntry{
		"traversal": {
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/../../escape.txt", body: []byte("x")},
		},
		"absolute": {
			{name: "manifest.json", body: mj},
			{name: "/tmp/escape.txt", body: []byte("x")},
		},
		"backslash": {
			{name: "manifest.json", body: mj},
			{name: `files\pi-main\a.jsonl`, body: []byte("x")},
		},
		"symlink": {
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		},
		"hardlink": {
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/link", typeflag: tar.TypeLink, linkname: "manifest.json"},
		},
		"fifo": {
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/fifo", typeflag: tar.TypeFifo},
		},
		"unexpected root": {
			{name: "manifest.json", body: mj},
			{name: "other/a.jsonl", body: []byte("x")},
		},
		"manifest duplicate": {
			{name: "manifest.json", body: mj},
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/a.jsonl", body: []byte("x")},
		},
		"non-normalized": {
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/./a.jsonl", body: []byte("x")},
		},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst")
			if _, err := UnpackSafe(bytes.NewReader(makeTarGz(t, entries)), dst, Limits{}); err == nil {
				t.Fatalf("UnpackSafe accepted unsafe archive %s", name)
			}
			// No archive entry may be written outside dst.
			parent := filepath.Dir(dst)
			if _, err := os.Stat(filepath.Join(parent, "escape.txt")); err == nil {
				t.Fatal("archive escaped destination")
			}
		})
	}
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestUnpackRejectsManifestMismatchAndMissing(t *testing.T) {
	m := validManifest()
	m.Files = []FileEntry{{
		Path: "files/pi-main/a.jsonl", SourceID: "pi-main", Agent: "pi",
		RelativePath: "a.jsonl", Size: 1, SHA256: sha256Hex([]byte("y")),
	}}
	mj := manifestJSON(t, m)
	t.Run("hash mismatch", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "dst")
		b := makeTarGz(t, []tarEntry{{name: "manifest.json", body: mj}, {name: "files/pi-main/a.jsonl", body: []byte("x")}})
		if _, err := UnpackSafe(bytes.NewReader(b), dst, Limits{}); err == nil {
			t.Fatal("accepted hash mismatch")
		}
	})
	t.Run("missing file", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "dst")
		b := makeTarGz(t, []tarEntry{{name: "manifest.json", body: mj}})
		if _, err := UnpackSafe(bytes.NewReader(b), dst, Limits{}); err == nil {
			t.Fatal("accepted missing file")
		}
	})
	t.Run("extra file", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "dst")
		b := makeTarGz(t, []tarEntry{
			{name: "manifest.json", body: mj},
			{name: "files/pi-main/a.jsonl", body: []byte("x")},
			{name: "files/pi-main/b.jsonl", body: []byte("z")},
		})
		if _, err := UnpackSafe(bytes.NewReader(b), dst, Limits{}); err == nil {
			t.Fatal("accepted extra file")
		}
	})
	t.Run("missing manifest", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "dst")
		b := makeTarGz(t, []tarEntry{{name: "files/pi-main/a.jsonl", body: []byte("x")}})
		if _, err := UnpackSafe(bytes.NewReader(b), dst, Limits{}); err == nil {
			t.Fatal("accepted bundle without manifest")
		}
	})
}

func TestUnpackEnforcesLimits(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.jsonl")
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), 1024), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	_, _, err := Pack(validManifest(), []FileInput{{
		SourceID: "pi-main", Agent: "pi", RelativePath: "big.jsonl", Path: big,
	}}, &buf, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]Limits{
		"max file":       {MaxFileBytes: 100},
		"max unpacked":   {MaxUnpackedBytes: 100},
		"max compressed": {MaxBundleBytes: 16},
		"manifest max":   {ManifestMaxBytes: 8},
	}
	for name, limits := range cases {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "dst")
			_, err := UnpackSafe(bytes.NewReader(buf.Bytes()), dst, limits)
			if err == nil {
				t.Fatalf("UnpackSafe accepted limits %s", name)
			}
			if name == "max compressed" && !errors.Is(err, ErrBundleTooLarge) {
				t.Fatalf("expected ErrBundleTooLarge, got %v", err)
			}
		})
	}
}

func TestUnpackRejectsCorruptAndNonEmptyDest(t *testing.T) {
	if _, err := UnpackSafe(strings.NewReader("not a gzip stream"), filepath.Join(t.TempDir(), "dst"), Limits{}); err == nil {
		t.Fatal("accepted corrupt gzip")
	}
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, "existing"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, _, err := Pack(validManifest(), []FileInput{{SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", Path: f}}, &buf, Limits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := UnpackSafe(bytes.NewReader(buf.Bytes()), dst, Limits{}); err == nil {
		t.Fatal("accepted non-empty destination")
	}
}

func TestReadManifestStrict(t *testing.T) {
	m := validManifest()
	m.Files = []FileEntry{{
		Path: "files/pi-main/a.jsonl", SourceID: "pi-main", Agent: "pi",
		RelativePath: "a.jsonl", Size: 1, SHA256: strings.Repeat("a", 64),
	}}
	data := manifestJSON(t, m)
	got, err := ReadManifest(bytes.NewReader(data), Limits{})
	if err != nil {
		t.Fatalf("ReadManifest: %v", err)
	}
	if got.DeviceID != "dev-1" {
		t.Fatalf("device = %q", got.DeviceID)
	}
	// Unknown fields and trailing content are rejected.
	unknown := strings.Replace(string(data), `{"schema_version":1`, `{"schema_version":1,"extra":true`, 1)
	if _, err := ReadManifest(strings.NewReader(unknown), Limits{}); err == nil {
		t.Fatal("accepted unknown field")
	}
	if _, err := ReadManifest(io.MultiReader(strings.NewReader(string(data)), strings.NewReader("{}")), Limits{}); err == nil {
		t.Fatal("accepted trailing JSON")
	}
}
