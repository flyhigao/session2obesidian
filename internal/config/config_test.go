package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func baseConfig(t *testing.T) *Config {
	t.Helper()
	root := t.TempDir()
	return &Config{
		Schema:         Schema,
		DeviceID:       "dev-1",
		DeviceName:     "Dev",
		Timezone:       "UTC",
		VaultRepo:      filepath.Join(root, "vault"),
		RawSessionsDir: "raw-sessions",
		VocabPath:      filepath.Join(root, "vocab.yaml"),
		Sources: SourceConfig{
			PiRoot:    filepath.Join(root, "pi"),
			DshHome:   filepath.Join(root, "dsh"),
			AgentDump: filepath.Join(root, "agent-dump"),
		},
		Projects: []Project{{Name: "Demo", Path: filepath.Join(root, "code")}},
	}
}

func TestValidateNormalizesProjectNote(t *testing.T) {
	c := baseConfig(t)
	c.Projects = []Project{
		{Name: "A/B", Path: "/tmp/a"},
		{Name: "Path Note", Path: "/tmp/b", ProjectNote: "02-Projects//custom/./note"},
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got, want := c.RawSessionsDir, "raw-sessions"; got != want {
		t.Fatalf("RawSessionsDir=%q want %q", got, want)
	}
	if got, want := c.Projects[0].ProjectNote, "02-Projects/A-B.md"; got != want {
		t.Fatalf("default note=%q want %q", got, want)
	}
	if got, want := c.Projects[1].ProjectNote, "02-Projects/custom/note.md"; got != want {
		t.Fatalf("normalized note=%q want %q", got, want)
	}
	// Unknown trailing slash paths are cleaned.
	c2 := baseConfig(t)
	c2.RawSessionsDir = "./raw//sessions/"
	if err := c2.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got, want := c2.RawSessionsDir, "raw/sessions"; got != want {
		t.Fatalf("RawSessionsDir=%q want %q", got, want)
	}
}

func TestValidateRejectsUnsafeOrAmbiguousPaths(t *testing.T) {
	cases := []struct {
		name string
		mod  func(c *Config)
		want string
	}{
		{"raw escape", func(c *Config) { c.RawSessionsDir = "../raw" }, "raw_sessions_dir"},
		{"raw absolute", func(c *Config) { c.RawSessionsDir = "/raw" }, "raw_sessions_dir"},
		{"project escape", func(c *Config) { c.Projects[0].ProjectNote = "../escape.md" }, "note path"},
		{"duplicate project path", func(c *Config) {
			c.Projects = append(c.Projects, Project{Name: "Other", Path: c.Projects[0].Path + "/"})
		}, "share the same path"},
		{"duplicate project note", func(c *Config) {
			c.Projects = append(c.Projects, Project{Name: "Other", Path: "/tmp/other", ProjectNote: "02-Projects/Demo.md"})
			c.Projects[0].ProjectNote = "02-Projects/Demo.md"
		}, "share the same note path"},
		{"note conflicts with raw dir", func(c *Config) { c.Projects[0].ProjectNote = "raw-sessions/index.md" }, "conflicts with raw_sessions_dir"},
		{"raw dir under note path", func(c *Config) {
			c.Projects[0].ProjectNote = "02-Projects/demo.md"
			c.RawSessionsDir = "02-Projects/demo.md/raw"
		}, "conflicts with raw_sessions_dir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseConfig(t)
			tc.mod(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error=%v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLoadRejectsMalformedNotePath(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	cfgPath := filepath.Join(dir, "config.yaml")
	content := `schema: 1
device_id: dev-1
device_name: Dev
timezone: UTC
vault_repo: ` + filepath.Join(root, "vault") + `
raw_sessions_dir: raw-sessions
vocab_path: ` + filepath.Join(root, "vocab.yaml") + `
sources:
  pi_root: ` + filepath.Join(root, "pi") + `
  dsh_home: ` + filepath.Join(root, "dsh") + `
  agent_dump: ` + filepath.Join(root, "agent-dump") + `
projects:
  - name: Demo
    path: ` + filepath.Join(root, "code") + `
    project_note: /absolute.md
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(cfgPath); err == nil || !strings.Contains(err.Error(), "relative path") {
		t.Fatalf("Load error=%v, want relative path error", err)
	}
}

func TestValidateDshHomes(t *testing.T) {
	c := baseConfig(t)
	extra := filepath.Join(filepath.Dir(c.Sources.DshHome), "dsh-backup")
	c.Sources.DshHomes = []string{c.Sources.DshHome, extra, extra + "/"}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got, want := len(c.Sources.DshHomes), 1; got != want || c.Sources.DshHomes[0] != filepath.Clean(extra) {
		t.Fatalf("DshHomes=%v want only %q", c.Sources.DshHomes, extra)
	}
	if roots := c.Sources.DshRoots(); len(roots) != 2 || roots[0] != c.Sources.DshHome || roots[1] != filepath.Clean(extra) {
		t.Fatalf("DshRoots=%v", roots)
	}

	c2 := baseConfig(t)
	c2.Sources.DshHomes = []string{"relative/backup"}
	if err := c2.Validate(); err == nil || !strings.Contains(err.Error(), "dsh_homes[0]") {
		t.Fatalf("Validate error=%v, want dsh_homes path error", err)
	}
}
