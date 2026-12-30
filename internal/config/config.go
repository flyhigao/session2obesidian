package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const Schema = 1

type ExtraSource struct {
	Agent string `yaml:"agent" json:"agent"`
	Root  string `yaml:"root" json:"root"`
}

type SourceConfig struct {
	PiRoot                  string        `yaml:"pi_root" json:"pi_root"`
	ExtraSources            []ExtraSource `yaml:"extra_sources,omitempty" json:"extra_sources,omitempty"`
	DshHome                 string        `yaml:"dsh_home" json:"dsh_home"`
	DshHomes                []string      `yaml:"dsh_homes,omitempty" json:"dsh_homes,omitempty"`
	AgentDump               string        `yaml:"agent_dump" json:"agent_dump"`
	AgentDumpTimeoutSeconds int           `yaml:"agent_dump_timeout_seconds,omitempty" json:"agent_dump_timeout_seconds,omitempty"`
}

// DshRoots returns the primary DSH home followed by any additional homes,
// deduplicated in config order.
func (s SourceConfig) DshRoots() []string {
	roots := make([]string, 0, 1+len(s.DshHomes))
	seen := map[string]bool{}
	for _, raw := range append([]string{s.DshHome}, s.DshHomes...) {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		if seen[p] {
			continue
		}
		seen[p] = true
		roots = append(roots, p)
	}
	return roots
}

type Project struct {
	Name        string `yaml:"name" json:"name"`
	Path        string `yaml:"path" json:"path"`
	ProjectNote string `yaml:"project_note,omitempty" json:"project_note,omitempty"`
}

// TitleModelConfig configures the optional OpenAI-compatible model used to
// summarize session titles from untitled sessions. An empty config disables
// model calls and keeps the deterministic local fallback.
type TitleModelConfig struct {
	BaseURL            string         `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	FallbackBaseURLs   []string       `yaml:"fallback_base_urls,omitempty" json:"fallback_base_urls,omitempty"`
	Model              string         `yaml:"model,omitempty" json:"model,omitempty"`
	APIKey             string         `yaml:"api_key,omitempty" json:"-"`
	APIKeyEnv          string         `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	TimeoutSeconds     int            `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
	InsecureSkipVerify bool           `yaml:"tls_insecure_skip_verify,omitempty" json:"tls_insecure_skip_verify,omitempty"`
	ChatTemplateKwargs map[string]any `yaml:"chat_template_kwargs,omitempty" json:"chat_template_kwargs,omitempty"`
	ReasoningEffort    string         `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
}

// Enabled reports whether any title model setting is present.
func (t *TitleModelConfig) Enabled() bool {
	return strings.TrimSpace(t.BaseURL) != "" || len(t.FallbackBaseURLs) > 0 || strings.TrimSpace(t.Model) != "" ||
		strings.TrimSpace(t.APIKey) != "" || strings.TrimSpace(t.APIKeyEnv) != ""
}

// ResolveAPIKey returns the configured API key, or reads it from the named
// environment variable when api_key is absent.
func (t *TitleModelConfig) ResolveAPIKey() (string, error) {
	if key := strings.TrimSpace(t.APIKey); key != "" {
		return key, nil
	}
	name := strings.TrimSpace(t.APIKeyEnv)
	if name == "" {
		return "", errors.New("config: title_model.api_key or title_model.api_key_env is required")
	}
	key := strings.TrimSpace(os.Getenv(name))
	if key == "" {
		return "", fmt.Errorf("config: environment variable %s is empty", name)
	}
	return key, nil
}

func (t *TitleModelConfig) Validate() error {
	if !t.Enabled() {
		return nil
	}
	t.BaseURL = strings.TrimSpace(t.BaseURL)
	t.Model = strings.TrimSpace(t.Model)
	t.APIKey = strings.TrimSpace(t.APIKey)
	t.APIKeyEnv = strings.TrimSpace(t.APIKeyEnv)
	t.ReasoningEffort = strings.ToLower(strings.TrimSpace(t.ReasoningEffort))
	if t.BaseURL == "" {
		return errors.New("config: title_model.base_url is required when title_model is configured")
	}
	if err := validateModelBaseURL("title_model.base_url", t.BaseURL); err != nil {
		return err
	}
	seen := map[string]bool{strings.TrimRight(t.BaseURL, "/"): true}
	fallbacks := make([]string, 0, len(t.FallbackBaseURLs))
	for i, raw := range t.FallbackBaseURLs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if err := validateModelBaseURL(fmt.Sprintf("title_model.fallback_base_urls[%d]", i), raw); err != nil {
			return err
		}
		key := strings.TrimRight(raw, "/")
		if seen[key] {
			continue
		}
		seen[key] = true
		fallbacks = append(fallbacks, raw)
	}
	t.FallbackBaseURLs = fallbacks
	if t.Model == "" {
		return errors.New("config: title_model.model is required when title_model is configured")
	}
	if t.APIKey == "" && t.APIKeyEnv == "" {
		return errors.New("config: title_model.api_key or title_model.api_key_env is required")
	}
	if t.TimeoutSeconds < 0 {
		return errors.New("config: title_model.timeout_seconds must be >= 0")
	}
	if t.TimeoutSeconds == 0 {
		t.TimeoutSeconds = 30
	}
	return nil
}

func validateModelBaseURL(field, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("config: %s %q must be an http or https URL", field, raw)
	}
	return nil
}

// Default external taxonomy sources used by the semantic tag sync command.
const (
	DefaultTechTaxonomyRelease = "2026.10.7"
	DefaultGitHubExploreRef    = "661c2d841f651967517a0908bbcd8beef67230ca"
)

// TaxonomyConfig controls the external technology/topic library and the model
// used to extract evidence-backed semantic tags for sessions.
type TaxonomyConfig struct {
	Enabled             bool           `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	TechTaxonomyRelease string         `yaml:"tech_taxonomy_release,omitempty" json:"tech_taxonomy_release,omitempty"`
	TechTaxonomyURL     string         `yaml:"tech_taxonomy_url,omitempty" json:"tech_taxonomy_url,omitempty"`
	GitHubExploreRef    string         `yaml:"github_explore_ref,omitempty" json:"github_explore_ref,omitempty"`
	GitHubExploreURL    string         `yaml:"github_explore_url,omitempty" json:"github_explore_url,omitempty"`
	BaseURL             string         `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	FallbackBaseURLs    []string       `yaml:"fallback_base_urls,omitempty" json:"fallback_base_urls,omitempty"`
	Model               string         `yaml:"model,omitempty" json:"model,omitempty"`
	APIKey              string         `yaml:"api_key,omitempty" json:"-"`
	APIKeyEnv           string         `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	TimeoutSeconds      int            `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
	InsecureSkipVerify  bool           `yaml:"tls_insecure_skip_verify,omitempty" json:"tls_insecure_skip_verify,omitempty"`
	ChatTemplateKwargs  map[string]any `yaml:"chat_template_kwargs,omitempty" json:"chat_template_kwargs,omitempty"`
	PromptVersion       string         `yaml:"prompt_version,omitempty" json:"prompt_version,omitempty"`
	MaxChunkRunes       int            `yaml:"max_chunk_runes,omitempty" json:"max_chunk_runes,omitempty"`
	MaxPrimaryTags      int            `yaml:"max_primary_tags,omitempty" json:"max_primary_tags,omitempty"`
	MaxSupportingTags   int            `yaml:"max_supporting_tags,omitempty" json:"max_supporting_tags,omitempty"`
	MinConfidence       float64        `yaml:"min_confidence,omitempty" json:"min_confidence,omitempty"`
	ReasoningEffort     string         `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	ChunkMaxTokens      int            `yaml:"chunk_max_tokens,omitempty" json:"chunk_max_tokens,omitempty"`
	FinalMaxTokens      int            `yaml:"final_max_tokens,omitempty" json:"final_max_tokens,omitempty"`
}

// EffectiveModel merges taxonomy model settings over the title model fallback.
func (t *TaxonomyConfig) EffectiveModel(fallback TitleModelConfig) TitleModelConfig {
	m := fallback
	if strings.TrimSpace(t.BaseURL) != "" {
		m.BaseURL = t.BaseURL
		// An explicitly configured taxonomy endpoint owns its fallback chain;
		// do not silently send taxonomy traffic to the title model's fallback.
		m.FallbackBaseURLs = append([]string(nil), t.FallbackBaseURLs...)
	} else if len(t.FallbackBaseURLs) > 0 {
		m.FallbackBaseURLs = append([]string(nil), t.FallbackBaseURLs...)
	}
	if strings.TrimSpace(t.Model) != "" {
		m.Model = t.Model
	}
	if strings.TrimSpace(t.APIKey) != "" {
		m.APIKey = t.APIKey
		m.APIKeyEnv = ""
	} else if strings.TrimSpace(t.APIKeyEnv) != "" {
		m.APIKey = ""
		m.APIKeyEnv = t.APIKeyEnv
	}
	if t.TimeoutSeconds > 0 {
		m.TimeoutSeconds = t.TimeoutSeconds
	} else if m.TimeoutSeconds == 0 {
		m.TimeoutSeconds = 60
	}
	if t.InsecureSkipVerify {
		m.InsecureSkipVerify = true
	}
	if t.ChatTemplateKwargs != nil {
		m.ChatTemplateKwargs = t.ChatTemplateKwargs
	}
	if effort := strings.TrimSpace(t.ReasoningEffort); effort != "" {
		m.ReasoningEffort = effort
	}
	return m
}

// Validate applies defaults and checks the external sources and model config.
func (t *TaxonomyConfig) Validate(fallback TitleModelConfig) error {
	t.TechTaxonomyRelease = strings.TrimSpace(t.TechTaxonomyRelease)
	if t.TechTaxonomyRelease == "" {
		t.TechTaxonomyRelease = DefaultTechTaxonomyRelease
	}
	t.GitHubExploreRef = strings.TrimSpace(t.GitHubExploreRef)
	if t.GitHubExploreRef == "" {
		t.GitHubExploreRef = DefaultGitHubExploreRef
	}
	t.TechTaxonomyURL = strings.TrimSpace(t.TechTaxonomyURL)
	if t.TechTaxonomyURL == "" {
		t.TechTaxonomyURL = fmt.Sprintf("https://raw.githubusercontent.com/east-interactive/technology-taxonomy/v%s/releases/%s/taxonomy.json", t.TechTaxonomyRelease, t.TechTaxonomyRelease)
	}
	t.GitHubExploreURL = strings.TrimSpace(t.GitHubExploreURL)
	if t.GitHubExploreURL == "" {
		t.GitHubExploreURL = fmt.Sprintf("https://github.com/github/explore/archive/%s.tar.gz", t.GitHubExploreRef)
	}
	for name, raw := range map[string]string{
		"taxonomy.tech_taxonomy_url":  t.TechTaxonomyURL,
		"taxonomy.github_explore_url": t.GitHubExploreURL,
	} {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("config: %s %q must be an http or https URL", name, raw)
		}
	}
	t.PromptVersion = strings.TrimSpace(t.PromptVersion)
	if t.PromptVersion == "" {
		t.PromptVersion = "tags-v4"
	}
	t.ReasoningEffort = strings.ToLower(strings.TrimSpace(t.ReasoningEffort))
	if t.ChunkMaxTokens < 0 {
		return errors.New("config: taxonomy.chunk_max_tokens must be >= 0")
	}
	if t.ChunkMaxTokens == 0 {
		t.ChunkMaxTokens = 1800
	}
	if t.FinalMaxTokens < 0 {
		return errors.New("config: taxonomy.final_max_tokens must be >= 0")
	}
	if t.FinalMaxTokens == 0 {
		t.FinalMaxTokens = 2400
	}
	if t.MaxChunkRunes < 0 {
		return errors.New("config: taxonomy.max_chunk_runes must be >= 0")
	}
	if t.MaxChunkRunes == 0 {
		t.MaxChunkRunes = 12000
	}
	if t.MaxPrimaryTags < 0 {
		return errors.New("config: taxonomy.max_primary_tags must be >= 0")
	}
	if t.MaxPrimaryTags == 0 {
		t.MaxPrimaryTags = 5
	}
	if t.MaxSupportingTags < 0 {
		return errors.New("config: taxonomy.max_supporting_tags must be >= 0")
	}
	if t.MaxSupportingTags == 0 {
		t.MaxSupportingTags = 3
	}
	if t.MinConfidence < 0 || t.MinConfidence > 1 {
		return errors.New("config: taxonomy.min_confidence must be between 0 and 1")
	}
	if t.MinConfidence == 0 {
		t.MinConfidence = 0.6
	}
	if !t.Enabled {
		return nil
	}
	model := t.EffectiveModel(fallback)
	if err := model.Validate(); err != nil {
		return fmt.Errorf("taxonomy model: %w", err)
	}
	return nil
}

type GitConfig struct {
	Remote              string `yaml:"remote,omitempty" json:"remote,omitempty"`
	Branch              string `yaml:"branch,omitempty" json:"branch,omitempty"`
	UserName            string `yaml:"user_name,omitempty" json:"user_name,omitempty"`
	UserEmail           string `yaml:"user_email,omitempty" json:"user_email,omitempty"`
	AutoPublish         bool   `yaml:"auto_publish,omitempty" json:"auto_publish,omitempty"`
	RetryLimit          int    `yaml:"retry_limit,omitempty" json:"retry_limit,omitempty"`
	RetryBackoffSeconds int    `yaml:"retry_backoff_seconds,omitempty" json:"retry_backoff_seconds,omitempty"`
}

// EnhancementConfig controls optional model-assisted knowledge extraction.
// It is disabled by default and every enabling configuration must carry an
// explicit consent generation so cached requests and stale responses are
// isolated when consent is withdrawn or renewed.
type EnhancementConfig struct {
	Enabled            bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	ConsentGeneration  int      `yaml:"consent_generation,omitempty" json:"consent_generation,omitempty"`
	Provider           string   `yaml:"provider,omitempty" json:"provider,omitempty"`
	BaseURL            string   `yaml:"base_url,omitempty" json:"base_url,omitempty"`
	Model              string   `yaml:"model,omitempty" json:"model,omitempty"`
	APIKey             string   `yaml:"api_key,omitempty" json:"-"`
	APIKeyEnv          string   `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	TimeoutSeconds     int      `yaml:"timeout_seconds,omitempty" json:"timeout_seconds,omitempty"`
	DailyBudget        int      `yaml:"daily_budget,omitempty" json:"daily_budget,omitempty"`
	InputRuneLimit     int      `yaml:"input_rune_limit,omitempty" json:"input_rune_limit,omitempty"`
	AutoAdopt          bool     `yaml:"auto_adopt,omitempty" json:"auto_adopt,omitempty"`
	AutoAdoptWhitelist []string `yaml:"auto_adopt_whitelist,omitempty" json:"auto_adopt_whitelist,omitempty"`
	PromptVersion      string   `yaml:"prompt_version,omitempty" json:"prompt_version,omitempty"`
	InsecureSkipVerify bool     `yaml:"tls_insecure_skip_verify,omitempty" json:"tls_insecure_skip_verify,omitempty"`
}

func (e *EnhancementConfig) ResolveAPIKey() (string, error) {
	if key := strings.TrimSpace(e.APIKey); key != "" {
		return key, nil
	}
	name := strings.TrimSpace(e.APIKeyEnv)
	if name == "" {
		return "", errors.New("config: enhancement.api_key or enhancement.api_key_env is required")
	}
	key := strings.TrimSpace(os.Getenv(name))
	if key == "" {
		return "", fmt.Errorf("config: environment variable %s is empty", name)
	}
	return key, nil
}

func (e *EnhancementConfig) Validate() error {
	if !e.Enabled {
		return nil
	}
	e.Provider = strings.TrimSpace(e.Provider)
	if e.Provider == "" {
		e.Provider = "openai-compatible"
	}
	if e.Provider != "openai-compatible" {
		return fmt.Errorf("config: enhancement.provider %q is not supported", e.Provider)
	}
	e.BaseURL = strings.TrimSpace(e.BaseURL)
	e.Model = strings.TrimSpace(e.Model)
	e.APIKey = strings.TrimSpace(e.APIKey)
	e.APIKeyEnv = strings.TrimSpace(e.APIKeyEnv)
	if e.ConsentGeneration < 1 {
		return errors.New("config: enhancement.consent_generation must be >= 1 when enhancement is enabled")
	}
	if e.BaseURL == "" {
		return errors.New("config: enhancement.base_url is required when enhancement is enabled")
	}
	u, err := url.Parse(e.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("config: enhancement.base_url %q must be an http or https URL", e.BaseURL)
	}
	if e.Model == "" {
		return errors.New("config: enhancement.model is required when enhancement is enabled")
	}
	if e.APIKey == "" && e.APIKeyEnv == "" {
		return errors.New("config: enhancement.api_key or enhancement.api_key_env is required when enhancement is enabled")
	}
	if e.TimeoutSeconds < 0 {
		return errors.New("config: enhancement.timeout_seconds must be >= 0")
	}
	if e.TimeoutSeconds == 0 {
		e.TimeoutSeconds = 30
	}
	if e.DailyBudget < 0 {
		return errors.New("config: enhancement.daily_budget must be >= 0")
	}
	if e.DailyBudget == 0 {
		e.DailyBudget = 2
	}
	if e.InputRuneLimit < 0 {
		return errors.New("config: enhancement.input_rune_limit must be >= 0")
	}
	if e.InputRuneLimit == 0 {
		e.InputRuneLimit = 8000
	}
	if strings.TrimSpace(e.PromptVersion) == "" {
		e.PromptVersion = "v1"
	}
	if e.AutoAdopt {
		seen := map[string]bool{}
		cleaned := make([]string, 0, len(e.AutoAdoptWhitelist))
		for _, raw := range e.AutoAdoptWhitelist {
			id := strings.TrimSpace(raw)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			cleaned = append(cleaned, id)
		}
		e.AutoAdoptWhitelist = cleaned
	}
	return nil
}

// ScheduleConfig controls the periodic scheduled scan service. P0 manual
// scans remain available regardless of the schedule state.
type ScheduleConfig struct {
	Enabled         bool `yaml:"enabled" json:"enabled"`
	IntervalMinutes int  `yaml:"interval_minutes,omitempty" json:"interval_minutes,omitempty"`
	IdleMinutes     int  `yaml:"idle_minutes,omitempty" json:"idle_minutes,omitempty"`
}

// ActivityConfig controls conservative activity gating used by scheduled
// scans. Manual scans do not use these thresholds.
type ActivityConfig struct {
	StartupGraceSeconds int  `yaml:"startup_grace_seconds,omitempty" json:"startup_grace_seconds,omitempty"`
	PollSeconds         int  `yaml:"poll_seconds,omitempty" json:"poll_seconds,omitempty"`
	Strict              bool `yaml:"strict,omitempty" json:"strict,omitempty"`
}

type Config struct {
	Schema          int               `yaml:"schema" json:"schema"`
	DeviceID        string            `yaml:"device_id" json:"device_id"`
	DeviceName      string            `yaml:"device_name" json:"device_name"`
	Timezone        string            `yaml:"timezone" json:"timezone"`
	VaultRepo       string            `yaml:"vault_repo" json:"vault_repo"`
	RawSessionsDir  string            `yaml:"raw_sessions_dir" json:"raw_sessions_dir"`
	AttachmentsDir  string            `yaml:"attachments_dir,omitempty" json:"attachments_dir,omitempty"`
	VocabPath       string            `yaml:"vocab_path" json:"vocab_path"`
	RedactRulesPath string            `yaml:"redact_rules_path,omitempty" json:"redact_rules_path,omitempty"`
	Sources         SourceConfig      `yaml:"sources" json:"sources"`
	Projects        []Project         `yaml:"projects" json:"projects"`
	Git             GitConfig         `yaml:"git" json:"git"`
	TitleModel      TitleModelConfig  `yaml:"title_model,omitempty" json:"title_model,omitempty"`
	Taxonomy        TaxonomyConfig    `yaml:"taxonomy,omitempty" json:"taxonomy,omitempty"`
	Enhancement     EnhancementConfig `yaml:"enhancement,omitempty" json:"enhancement,omitempty"`
	Schedule        ScheduleConfig    `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	Activity        ActivityConfig    `yaml:"activity,omitempty" json:"activity,omitempty"`
	ConfigDir       string            `yaml:"-" json:"-"`
	Path            string            `yaml:"-" json:"-"`
}

func ConfigDir() (string, error) {
	if d := strings.TrimSpace(os.Getenv("S2O_CONFIG_DIR")); d != "" {
		return filepath.Abs(d)
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "s2o"), nil
}

func DefaultConfigPath() (string, error) {
	d, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "config.yaml"), nil
}

func DefaultDBPath() (string, error) {
	if p := strings.TrimSpace(os.Getenv("S2O_DB")); p != "" {
		return filepath.Abs(p)
	}
	d, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "state.db"), nil
}

func DefaultConfigPathIn(dir string) string { return filepath.Join(dir, "config.yaml") }
func DefaultVocabPathIn(dir string) string  { return filepath.Join(dir, "vocab.yaml") }
func DefaultDBPathIn(dir string) string     { return filepath.Join(dir, "state.db") }

// Load reads and validates a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(false)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	c.Path, _ = filepath.Abs(path)
	c.ConfigDir = filepath.Dir(c.Path)
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func sanitizeNoteComponent(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\n', '\r', '\t':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), " .-")
	if out == "" {
		return "unknown"
	}
	return out
}

func normalizeVaultRelPath(raw, field string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("config: %s must be a relative path inside vault_repo", field)
	}
	slash := filepath.ToSlash(s)
	if strings.HasPrefix(slash, "/") || filepath.IsAbs(s) {
		return "", fmt.Errorf("config: %s must be a relative path inside vault_repo", field)
	}
	for _, seg := range strings.Split(slash, "/") {
		if seg == ".." {
			return "", fmt.Errorf("config: %s must not escape vault_repo", field)
		}
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(slash)))
	if clean == "." || clean == ".." || clean == "" || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", fmt.Errorf("config: %s must stay inside vault_repo", field)
	}
	return clean, nil
}

func relPathContains(parent, child string) bool {
	if parent == child {
		return true
	}
	return strings.HasPrefix(child, parent+"/")
}

func (c *Config) Validate() error {
	if c.Schema != Schema {
		return fmt.Errorf("unsupported config schema %d (want %d)", c.Schema, Schema)
	}
	if strings.TrimSpace(c.DeviceID) == "" {
		return errors.New("config: device_id is required")
	}
	for _, r := range c.DeviceID {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return fmt.Errorf("config: device_id %q must contain only lowercase letters, digits and hyphens", c.DeviceID)
		}
	}
	if strings.TrimSpace(c.DeviceName) == "" {
		return errors.New("config: device_name is required")
	}
	if _, err := time.LoadLocation(c.Timezone); err != nil {
		return fmt.Errorf("config: invalid timezone %q: %w", c.Timezone, err)
	}
	if c.VaultRepo == "" {
		return errors.New("config: vault_repo is required")
	}
	if !filepath.IsAbs(c.VaultRepo) {
		return errors.New("config: vault_repo must be an absolute path")
	}
	c.VaultRepo = filepath.Clean(c.VaultRepo)
	rawDir, err := normalizeVaultRelPath(c.RawSessionsDir, "raw_sessions_dir")
	if err != nil {
		return err
	}
	c.RawSessionsDir = rawDir
	if c.VocabPath == "" || !filepath.IsAbs(c.VocabPath) {
		return errors.New("config: vocab_path must be an absolute path")
	}
	c.VocabPath = filepath.Clean(c.VocabPath)
	if c.Sources.PiRoot == "" || !filepath.IsAbs(c.Sources.PiRoot) {
		return errors.New("config: sources.pi_root must be an absolute path")
	}
	c.Sources.PiRoot = filepath.Clean(c.Sources.PiRoot)
	if c.Sources.DshHome == "" || !filepath.IsAbs(c.Sources.DshHome) {
		return errors.New("config: sources.dsh_home must be an absolute path")
	}
	c.Sources.DshHome = filepath.Clean(c.Sources.DshHome)
	if len(c.Sources.DshHomes) > 0 {
		cleaned := make([]string, 0, len(c.Sources.DshHomes))
		seen := map[string]bool{c.Sources.DshHome: true}
		for i, raw := range c.Sources.DshHomes {
			p := strings.TrimSpace(raw)
			if p == "" || !filepath.IsAbs(p) {
				return fmt.Errorf("config: sources.dsh_homes[%d] must be an absolute path", i)
			}
			p = filepath.Clean(p)
			if seen[p] {
				continue
			}
			seen[p] = true
			cleaned = append(cleaned, p)
		}
		c.Sources.DshHomes = cleaned
	}
	if c.Sources.AgentDump == "" || !filepath.IsAbs(c.Sources.AgentDump) {
		return errors.New("config: sources.agent_dump must be an absolute path")
	}
	c.Sources.AgentDump = filepath.Clean(c.Sources.AgentDump)
	if c.Sources.AgentDumpTimeoutSeconds < 0 {
		return errors.New("config: sources.agent_dump_timeout_seconds must be >= 0")
	}
	for i := range c.Sources.ExtraSources {
		x := &c.Sources.ExtraSources[i]
		x.Agent = strings.TrimSpace(x.Agent)
		x.Root = strings.TrimSpace(x.Root)
		if x.Agent == "" {
			return fmt.Errorf("config: sources.extra_sources[%d].agent is required", i)
		}
		for _, r := range x.Agent {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
				return fmt.Errorf("config: sources.extra_sources[%d].agent %q must contain only lowercase letters, digits, hyphens or underscores", i, x.Agent)
			}
		}
		if x.Root == "" || !filepath.IsAbs(x.Root) {
			return fmt.Errorf("config: sources.extra_sources[%d].root must be an absolute path", i)
		}
		x.Root = filepath.Clean(x.Root)
	}
	if strings.TrimSpace(c.RedactRulesPath) != "" {
		p := strings.TrimSpace(c.RedactRulesPath)
		if !filepath.IsAbs(p) {
			base := c.ConfigDir
			if base == "" {
				base = filepath.Dir(c.Path)
			}
			p = filepath.Join(base, p)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return fmt.Errorf("config: redact_rules_path: %w", err)
		}
		c.RedactRulesPath = filepath.Clean(abs)
	}
	if err := c.TitleModel.Validate(); err != nil {
		return err
	}
	if err := c.Taxonomy.Validate(c.TitleModel); err != nil {
		return err
	}
	if err := c.Enhancement.Validate(); err != nil {
		return err
	}
	if c.Git.RetryLimit == 0 {
		c.Git.RetryLimit = 3
	}
	if c.Git.RetryLimit < 1 || c.Git.RetryLimit > 10 {
		return errors.New("config: git.retry_limit must be between 1 and 10")
	}
	if c.Git.RetryBackoffSeconds == 0 {
		c.Git.RetryBackoffSeconds = 1
	}
	if c.Git.RetryBackoffSeconds < 1 || c.Git.RetryBackoffSeconds > 60 {
		return errors.New("config: git.retry_backoff_seconds must be between 1 and 60")
	}
	if len(c.Projects) == 0 {
		return errors.New("config: at least one project is required")
	}
	names := map[string]bool{}
	projectPaths := map[string]string{}
	projectNotes := map[string]string{}
	for i := range c.Projects {
		p := &c.Projects[i]
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			return fmt.Errorf("config: projects[%d].name is required", i)
		}
		if names[p.Name] {
			return fmt.Errorf("config: duplicate project name %q", p.Name)
		}
		names[p.Name] = true
		if p.Path == "" || !filepath.IsAbs(p.Path) {
			return fmt.Errorf("config: project %q path must be absolute", p.Name)
		}
		p.Path = filepath.Clean(p.Path)
		if other, exists := projectPaths[p.Path]; exists {
			return fmt.Errorf("config: projects %q and %q share the same path %s", other, p.Name, p.Path)
		}
		projectPaths[p.Path] = p.Name
		if strings.TrimSpace(p.ProjectNote) == "" {
			p.ProjectNote = "02-Projects/" + sanitizeNoteComponent(p.Name) + ".md"
		}
		note, err := normalizeVaultRelPath(p.ProjectNote, fmt.Sprintf("project %q note path", p.Name))
		if err != nil {
			return err
		}
		if !strings.HasSuffix(strings.ToLower(note), ".md") {
			note += ".md"
		}
		p.ProjectNote = note
		if relPathContains(c.RawSessionsDir, p.ProjectNote) || relPathContains(p.ProjectNote, c.RawSessionsDir) {
			return fmt.Errorf("config: project %q note path %q conflicts with raw_sessions_dir %q", p.Name, p.ProjectNote, c.RawSessionsDir)
		}
		if other, exists := projectNotes[p.ProjectNote]; exists {
			return fmt.Errorf("config: projects %q and %q share the same note path %s", other, p.Name, p.ProjectNote)
		}
		projectNotes[p.ProjectNote] = p.Name
	}
	if c.Git.UserName != "" && c.Git.UserEmail == "" || c.Git.UserName == "" && c.Git.UserEmail != "" {
		return errors.New("config: git.user_name and git.user_email must be set together")
	}
	if c.Schedule.IntervalMinutes < 0 {
		return errors.New("config: schedule.interval_minutes must be >= 0")
	}
	if c.Schedule.IntervalMinutes == 0 {
		c.Schedule.IntervalMinutes = 5
	}
	if c.Schedule.IntervalMinutes > 24*60 {
		return errors.New("config: schedule.interval_minutes must be <= 1440")
	}
	if c.Schedule.IdleMinutes < 0 {
		return errors.New("config: schedule.idle_minutes must be >= 0")
	}
	if c.Schedule.IdleMinutes == 0 {
		c.Schedule.IdleMinutes = 30
	}
	if c.Schedule.IdleMinutes > 30*24*60 {
		return errors.New("config: schedule.idle_minutes must be <= 43200")
	}
	if c.Activity.StartupGraceSeconds < 0 {
		return errors.New("config: activity.startup_grace_seconds must be >= 0")
	}
	if c.Activity.StartupGraceSeconds == 0 {
		c.Activity.StartupGraceSeconds = 120
	}
	if c.Activity.PollSeconds < 0 {
		return errors.New("config: activity.poll_seconds must be >= 0")
	}
	if c.Activity.PollSeconds == 0 {
		c.Activity.PollSeconds = 60
	}
	return nil
}

// Save writes the config atomically with mode 0600.
func (c *Config) Save() error {
	if c.Path == "" {
		return errors.New("config path is empty")
	}
	b, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.Path), ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, c.Path)
}

// FindProject returns the project with the longest matching root for cwd.
func (c *Config) FindProject(cwd string) (*Project, bool) {
	cwd = filepath.Clean(cwd)
	var best *Project
	bestLen := -1
	for i := range c.Projects {
		p := &c.Projects[i]
		root := filepath.Clean(p.Path)
		if !pathWithin(cwd, root) {
			continue
		}
		if len(root) > bestLen {
			best = p
			bestLen = len(root)
		}
	}
	return best, best != nil
}

func pathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// ProjectsSorted returns projects sorted by name for deterministic output.
func (c *Config) ProjectsSorted() []Project {
	out := append([]Project(nil), c.Projects...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// DetectTimezone returns the system IANA timezone when available.
func DetectTimezone() string {
	if link, err := os.Readlink("/etc/localtime"); err == nil {
		const marker = "zoneinfo/"
		if idx := strings.LastIndex(link, marker); idx >= 0 {
			tz := strings.TrimPrefix(link[idx+len(marker):], "/")
			if _, err := time.LoadLocation(tz); err == nil {
				return tz
			}
		}
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		tz := strings.TrimSpace(string(b))
		if tz != "" {
			if _, err := time.LoadLocation(tz); err == nil {
				return tz
			}
		}
	}
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	return "UTC"
}
