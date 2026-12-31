package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

type testConfigOptions struct {
	webdavURL      string
	maxBundleBytes int64
	sources        []map[string]any
	overrides      map[string]any
}

func writeTestConfig(t *testing.T, root string, opts testConfigOptions) string {
	t.Helper()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw := map[string]any{
		"schema":      1,
		"device_id":   "dev-1",
		"device_name": "test-device",
		"timezone":    "Asia/Shanghai",
		"webdav_url":  opts.webdavURL,
		"username":    "dev-1",
		"token_file":  tokenFile,
		"state_file":  filepath.Join(dir, "state", "state.json"),
		"cache_dir":   filepath.Join(dir, "cache"),
		"sources":     opts.sources,
	}
	if opts.sources == nil {
		raw["sources"] = []map[string]any{
			{"id": "pi-main", "agent": "pi", "root": root},
		}
	}
	if opts.maxBundleBytes != 0 {
		raw["max_bundle_bytes"] = opts.maxBundleBytes
	}
	for k, v := range opts.overrides {
		if v == nil {
			delete(raw, k)
		} else {
			raw[k] = v
		}
	}
	data, err := yaml.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func loadTestConfig(t *testing.T, root, webdavURL string, opts testConfigOptions) *Config {
	t.Helper()
	opts.webdavURL = webdavURL
	cfgPath := writeTestConfig(t, root, opts)
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return cfg
}

func TestLoadConfigValidAndNormalizes(t *testing.T) {
	root := t.TempDir()
	cfg := loadTestConfig(t, root, "https://example.test/dav/dev-1/inbox", testConfigOptions{})
	if cfg.WebDAVURL != "https://example.test/dav/dev-1/inbox/" {
		t.Fatalf("WebDAVURL = %q", cfg.WebDAVURL)
	}
	if cfg.MaxBundleBytes != 32<<20 {
		t.Fatalf("MaxBundleBytes = %d", cfg.MaxBundleBytes)
	}
	if len(cfg.Sources) != 1 || cfg.Sources[0].ID != "pi-main" || cfg.Sources[0].Agent != "pi" {
		t.Fatalf("sources = %+v", cfg.Sources)
	}
	if cfg.Location == nil || cfg.Location.String() != "Asia/Shanghai" {
		t.Fatalf("Location = %v", cfg.Location)
	}
	token, source, err := cfg.ResolveToken()
	if err != nil {
		t.Fatalf("ResolveToken: %v", err)
	}
	if token != "secret-token" {
		t.Fatalf("token = %q", token)
	}
	if !strings.HasPrefix(source, "file:") {
		t.Fatalf("token source = %q", source)
	}
}

func TestLoadConfigDefaultsStateAndCache(t *testing.T) {
	root := t.TempDir()
	cfgPath := writeTestConfig(t, root, testConfigOptions{
		webdavURL: "https://example.test/dav/dev-1/inbox/",
		overrides: map[string]any{"state_file": nil, "cache_dir": nil, "token_file": nil, "token_env": "S2O_TEST_TOKEN"},
	})
	t.Setenv("S2O_TEST_TOKEN", "env-token")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.StateFile == "" || cfg.CacheDir == "" {
		t.Fatalf("defaults missing: state=%q cache=%q", cfg.StateFile, cfg.CacheDir)
	}
	if filepath.Base(cfg.StateFile) != "state.json" || filepath.Base(cfg.CacheDir) != "bundles" {
		t.Fatalf("unexpected defaults: state=%q cache=%q", cfg.StateFile, cfg.CacheDir)
	}
	token, source, err := cfg.ResolveToken()
	if err != nil || token != "env-token" || source != "env:S2O_TEST_TOKEN" {
		t.Fatalf("ResolveToken = %q %q %v", token, source, err)
	}
}

func TestLoadConfigRejectsInvalidValues(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "state.json")
	linkRoot := filepath.Join(t.TempDir(), "link-root")
	if err := os.Symlink(root, linkRoot); err != nil {
		linkRoot = ""
	}
	cases := []struct {
		name string
		opts testConfigOptions
		want string
	}{
		{name: "schema", opts: testConfigOptions{overrides: map[string]any{"schema": 2}}, want: "unsupported config schema"},
		{name: "device", opts: testConfigOptions{overrides: map[string]any{"device_id": "Bad_ID"}}, want: "invalid device_id"},
		{name: "timezone", opts: testConfigOptions{overrides: map[string]any{"timezone": "Not/AZone"}}, want: "invalid timezone"},
		{name: "http public", opts: testConfigOptions{overrides: map[string]any{"webdav_url": "http://example.test/dav/"}}, want: "must use https"},
		{name: "userinfo", opts: testConfigOptions{overrides: map[string]any{"webdav_url": "https://user:pass@example.test/dav/"}}, want: "must not contain credentials"},
		{name: "query", opts: testConfigOptions{overrides: map[string]any{"webdav_url": "https://example.test/dav/?x=1"}}, want: "query or fragment"},
		{name: "no username", opts: testConfigOptions{overrides: map[string]any{"username": ""}}, want: "username is required"},
		{name: "both tokens", opts: testConfigOptions{overrides: map[string]any{"token_env": "X"}}, want: "exactly one of token_env or token_file"},
		{name: "no token", opts: testConfigOptions{overrides: map[string]any{"token_file": nil}}, want: "exactly one of token_env or token_file"},
		{name: "max bundle negative", opts: testConfigOptions{overrides: map[string]any{"max_bundle_bytes": -1}}, want: "must be positive"},
		{name: "max bundle too large", opts: testConfigOptions{overrides: map[string]any{"max_bundle_bytes": 32<<20 + 1}}, want: "exceeds protocol maximum"},
		{name: "no sources", opts: testConfigOptions{sources: []map[string]any{}}, want: "at least one source"},
		{name: "dup source", opts: testConfigOptions{sources: []map[string]any{
			{"id": "pi-main", "agent": "pi", "root": root},
			{"id": "pi-main", "agent": "pi", "root": root},
		}}, want: "duplicate id"},
		{name: "bad agent", opts: testConfigOptions{sources: []map[string]any{
			{"id": "pi-main", "agent": "Bad Agent", "root": root},
		}}, want: "invalid agent"},
		{name: "root missing", opts: testConfigOptions{sources: []map[string]any{
			{"id": "pi-main", "agent": "pi", "root": filepath.Join(root, "nope")},
		}}, want: "root"},
		{name: "state inside root", opts: testConfigOptions{overrides: map[string]any{"state_file": inside, "cache_dir": filepath.Join(t.TempDir(), "cache")}}, want: "must not be inside source root"},
	}
	if linkRoot != "" {
		cases = append(cases, struct {
			name string
			opts testConfigOptions
			want string
		}{name: "symlink root", opts: testConfigOptions{sources: []map[string]any{
			{"id": "pi-main", "agent": "pi", "root": linkRoot},
		}}, want: "must not be a symlink"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.opts.webdavURL == "" {
				tc.opts.webdavURL = "https://example.test/dav/dev-1/inbox/"
			}
			cfgPath := writeTestConfig(t, root, tc.opts)
			_, err := LoadConfig(cfgPath)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err, tc.want)
			}
		})
	}
}

func TestResolveTokenRejectsUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	cfg := loadTestConfig(t, root, "https://example.test/dav/dev-1/inbox/", testConfigOptions{})
	if err := os.Chmod(cfg.TokenFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cfg.ResolveToken(); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Fatalf("expected permissions error, got %v", err)
	}
	if err := os.Chmod(cfg.TokenFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.TokenFile, []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cfg.ResolveToken(); err == nil || !strings.Contains(err.Error(), "single line") {
		t.Fatalf("expected single-line error, got %v", err)
	}
}

func TestResolveTokenMissingEnvDoesNotLeak(t *testing.T) {
	root := t.TempDir()
	cfgPath := writeTestConfig(t, root, testConfigOptions{
		webdavURL: "https://example.test/dav/dev-1/inbox/",
		overrides: map[string]any{"token_file": nil, "token_env": "S2O_TEST_MISSING_TOKEN"},
	})
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = cfg.ResolveToken()
	if err == nil || !strings.Contains(err.Error(), "S2O_TEST_MISSING_TOKEN") {
		t.Fatalf("expected missing env error, got %v", err)
	}
}

func TestLatestDueSlot(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		now  time.Time
		want string
	}{
		{time.Date(2026, 12, 29, 0, 0, 0, 0, loc), "20261229T0000"},
		{time.Date(2026, 12, 29, 2, 59, 59, 0, loc), "20261229T0000"},
		{time.Date(2026, 12, 29, 3, 0, 0, 0, loc), "20261229T0300"},
		{time.Date(2026, 12, 29, 11, 59, 59, 0, loc), "20261229T0900"},
		{time.Date(2026, 12, 29, 12, 0, 0, 0, loc), "20261229T1200"},
		{time.Date(2026, 12, 29, 23, 59, 0, 0, loc), "20261229T2100"},
		{time.Date(2026, 12, 29, 16, 0, 0, 0, time.UTC), "20261230T0000"},
	}
	for _, tc := range cases {
		got, start, err := LatestDueSlot(tc.now, loc)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("LatestDueSlot(%s) = %s, want %s", tc.now, got, tc.want)
		}
		if start.Location() != loc {
			t.Errorf("slot start location = %v, want %v", start.Location(), loc)
		}
	}
	if _, _, err := LatestDueSlot(time.Now(), nil); err == nil {
		t.Fatal("expected error for nil location")
	}
}

func TestUploadIntervalConfig(t *testing.T) {
	root := t.TempDir()
	cfg := loadTestConfig(t, root, "https://example.test/dav/dev-1/inbox", testConfigOptions{
		overrides: map[string]any{"upload_interval_hours": 6},
	})
	if cfg.UploadInterval() != 6 {
		t.Fatalf("UploadInterval = %d, want 6", cfg.UploadInterval())
	}
	bad := writeTestConfig(t, root, testConfigOptions{
		webdavURL: "https://example.test/dav/dev-1/inbox/",
		overrides: map[string]any{"upload_interval_hours": 5},
	})
	if _, err := LoadConfig(bad); err == nil || !strings.Contains(err.Error(), "upload_interval_hours") {
		t.Fatalf("expected upload_interval_hours error, got %v", err)
	}
}

func TestLatestDueSlotWithInterval(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		now      time.Time
		interval int
		want     string
	}{
		{time.Date(2026, 12, 29, 2, 59, 0, 0, loc), 6, "20261229T0000"},
		{time.Date(2026, 12, 29, 5, 59, 0, 0, loc), 6, "20261229T0000"},
		{time.Date(2026, 12, 29, 6, 0, 0, 0, loc), 6, "20261229T0600"},
		{time.Date(2026, 12, 29, 11, 59, 0, 0, loc), 12, "20261229T0000"},
		{time.Date(2026, 12, 29, 12, 0, 0, 0, loc), 12, "20261229T1200"},
		{time.Date(2026, 12, 29, 23, 0, 0, 0, loc), 24, "20261229T0000"},
	}
	for _, tc := range cases {
		got, _, err := LatestDueSlotWithInterval(tc.now, loc, tc.interval)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("LatestDueSlotWithInterval(%s, %d) = %s, want %s", tc.now, tc.interval, got, tc.want)
		}
	}
	if _, _, err := LatestDueSlotWithInterval(time.Now(), loc, 5); err == nil {
		t.Fatal("expected error for interval not dividing 24")
	}
}
