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

func TestValidateTitleModel(t *testing.T) {
	if err := (&TitleModelConfig{}).Validate(); err != nil {
		t.Fatalf("empty TitleModel should be disabled: %v", err)
	}
	tm := TitleModelConfig{BaseURL: "https://example.test/v1", Model: "gpt-test", APIKey: "key"}
	if err := tm.Validate(); err != nil {
		t.Fatalf("valid TitleModel: %v", err)
	}
	if tm.TimeoutSeconds != 30 {
		t.Fatalf("default timeout=%d want 30", tm.TimeoutSeconds)
	}
	cases := []struct {
		name string
		tm   TitleModelConfig
		want string
	}{
		{"missing base", TitleModelConfig{Model: "m", APIKey: "k"}, "base_url"},
		{"bad scheme", TitleModelConfig{BaseURL: "ftp://example.test/v1", Model: "m", APIKey: "k"}, "base_url"},
		{"missing model", TitleModelConfig{BaseURL: "https://example.test/v1", APIKey: "k"}, "model"},
		{"missing key", TitleModelConfig{BaseURL: "https://example.test/v1", Model: "m"}, "api_key"},
		{"negative timeout", TitleModelConfig{BaseURL: "https://example.test/v1", Model: "m", APIKey: "k", TimeoutSeconds: -1}, "timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tm := tc.tm
			if err := tm.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error=%v want substring %q", err, tc.want)
			}
		})
	}
}

func TestTaxonomyReasoningAndMaxTokenConfig(t *testing.T) {
	title := TitleModelConfig{BaseURL: "https://example.test/v1", Model: "m", APIKey: "k", ReasoningEffort: " HIGH "}
	if err := title.Validate(); err != nil {
		t.Fatalf("title Validate: %v", err)
	}
	if title.ReasoningEffort != "high" {
		t.Fatalf("title reasoning_effort=%q want high", title.ReasoningEffort)
	}
	tax := TaxonomyConfig{Enabled: true, ReasoningEffort: "LOW", ChunkMaxTokens: 8192, FinalMaxTokens: 4096}
	if err := tax.Validate(title); err != nil {
		t.Fatalf("taxonomy Validate: %v", err)
	}
	if tax.ChunkMaxTokens != 8192 || tax.FinalMaxTokens != 4096 || tax.ReasoningEffort != "low" {
		t.Fatalf("taxonomy tokens/effort=%d/%d/%q", tax.ChunkMaxTokens, tax.FinalMaxTokens, tax.ReasoningEffort)
	}
	eff := tax.EffectiveModel(title)
	if eff.ReasoningEffort != "low" || eff.BaseURL != title.BaseURL || eff.Model != title.Model {
		t.Fatalf("effective model=%+v", eff)
	}
	inherited := TaxonomyConfig{Enabled: true}
	if err := inherited.Validate(title); err != nil {
		t.Fatalf("inherited Validate: %v", err)
	}
	if inherited.ChunkMaxTokens != 1800 || inherited.FinalMaxTokens != 2400 {
		t.Fatalf("defaults chunk=%d final=%d", inherited.ChunkMaxTokens, inherited.FinalMaxTokens)
	}
	if got := inherited.EffectiveModel(title).ReasoningEffort; got != "high" {
		t.Fatalf("inherited reasoning_effort=%q want high", got)
	}
	bad := TaxonomyConfig{ChunkMaxTokens: -1}
	if err := bad.Validate(title); err == nil || !strings.Contains(err.Error(), "chunk_max_tokens") {
		t.Fatalf("negative chunk_max_tokens error=%v", err)
	}
	bad = TaxonomyConfig{FinalMaxTokens: -1}
	if err := bad.Validate(title); err == nil || !strings.Contains(err.Error(), "final_max_tokens") {
		t.Fatalf("negative final_max_tokens error=%v", err)
	}
}

func TestTitleModelResolveAPIKey(t *testing.T) {
	t.Setenv("S2O_TEST_TITLE_KEY", "from-env")
	tm := TitleModelConfig{APIKey: "direct", APIKeyEnv: "S2O_TEST_TITLE_KEY"}
	key, err := tm.ResolveAPIKey()
	if err != nil || key != "direct" {
		t.Fatalf("direct key=%q err=%v", key, err)
	}
	tm.APIKey = ""
	key, err = tm.ResolveAPIKey()
	if err != nil || key != "from-env" {
		t.Fatalf("env key=%q err=%v", key, err)
	}
	t.Setenv("S2O_TEST_TITLE_KEY", "")
	if _, err := tm.ResolveAPIKey(); err == nil {
		t.Fatal("empty env key should fail")
	}
}

func TestValidateGitRetryDefaultsAndBounds(t *testing.T) {
	c := baseConfig(t)
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if c.Git.RetryLimit != 3 || c.Git.RetryBackoffSeconds != 1 {
		t.Fatalf("defaults limit=%d backoff=%d", c.Git.RetryLimit, c.Git.RetryBackoffSeconds)
	}
	c = baseConfig(t)
	c.Git.RetryLimit = 11
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "retry_limit") {
		t.Fatalf("retry_limit=11 expected error, got %v", err)
	}
	c = baseConfig(t)
	c.Git.RetryBackoffSeconds = 61
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "retry_backoff_seconds") {
		t.Fatalf("retry_backoff=61 expected error, got %v", err)
	}
}

func TestValidateEnhancementConfigAndResolveKey(t *testing.T) {
	c := baseConfig(t)
	if err := c.Validate(); err != nil {
		t.Fatalf("disabled enhancement should validate: %v", err)
	}
	c = baseConfig(t)
	c.Enhancement = EnhancementConfig{Enabled: true}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "consent_generation") {
		t.Fatalf("enabled without consent expected error, got %v", err)
	}
	c = baseConfig(t)
	c.Enhancement = EnhancementConfig{
		Enabled: true, ConsentGeneration: 1, BaseURL: "https://example.invalid/v1",
		Model: "mock-model", APIKeyEnv: "S2O_TEST_ENHANCE_KEY", AutoAdopt: true,
		AutoAdoptWhitelist: []string{" linux ", "linux", "", "git"},
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid enhancement: %v", err)
	}
	if c.Enhancement.Provider != "openai-compatible" || c.Enhancement.TimeoutSeconds != 30 ||
		c.Enhancement.DailyBudget != 2 || c.Enhancement.InputRuneLimit != 8000 ||
		c.Enhancement.PromptVersion != "v1" {
		t.Fatalf("defaults not applied: %+v", c.Enhancement)
	}
	if got := c.Enhancement.AutoAdoptWhitelist; len(got) != 2 || got[0] != "linux" || got[1] != "git" {
		t.Fatalf("whitelist=%v", got)
	}
	t.Setenv("S2O_TEST_ENHANCE_KEY", "secret-value")
	key, err := c.Enhancement.ResolveAPIKey()
	if err != nil || key != "secret-value" {
		t.Fatalf("resolved key=%q err=%v", key, err)
	}
	c = baseConfig(t)
	c.Enhancement = EnhancementConfig{
		Enabled: true, ConsentGeneration: 1, BaseURL: "ftp://example.invalid",
		Model: "mock-model", APIKey: "x",
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "base_url") {
		t.Fatalf("non-http URL expected error, got %v", err)
	}
	c = baseConfig(t)
	c.Enhancement = EnhancementConfig{
		Enabled: true, ConsentGeneration: 1, BaseURL: "https://example.invalid",
		Model: "mock-model", APIKey: "x", DailyBudget: -1,
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "daily_budget") {
		t.Fatalf("negative budget expected error, got %v", err)
	}
}
