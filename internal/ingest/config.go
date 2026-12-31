// Package ingest implements the center-server inbox scanner: it validates
// uploaded device bundles, archives raw content by SHA256, records ingest
// batches and queues central processing jobs.
package ingest

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/hostinfo"
)

// ConfigSchema is the supported s2o-server config schema version.
const ConfigSchema = 1

// LimitsConfig overrides bundle protocol limits. Zero values use protocol
// defaults.
type LimitsConfig struct {
	MaxBundleBytes   int64 `yaml:"max_bundle_bytes,omitempty"`
	MaxUnpackedBytes int64 `yaml:"max_unpacked_bytes,omitempty"`
	MaxFileBytes     int64 `yaml:"max_file_bytes,omitempty"`
	MaxFiles         int   `yaml:"max_files,omitempty"`
	ManifestMaxBytes int64 `yaml:"max_manifest_bytes,omitempty"`
}

// SourcesRootsConfig holds server-side evidence roots used by the existing
// app scanner besides the materialized device uploads. Empty values default
// to placeholder directories under work_dir during processing.
type SourcesRootsConfig struct {
	PiRoot                  string   `yaml:"pi_root,omitempty"`
	DshHome                 string   `yaml:"dsh_home,omitempty"`
	DshHomes                []string `yaml:"dsh_homes,omitempty"`
	AgentDump               string   `yaml:"agent_dump,omitempty"`
	AgentDumpTimeoutSeconds int      `yaml:"agent_dump_timeout_seconds,omitempty"`
}

// UnmarshalYAML accepts both the mapping form and an empty sequence/null,
// matching the documented draft config (`sources_roots: []`). Unknown mapping
// keys are rejected like the rest of the strict config decoder.
func (s *SourcesRootsConfig) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.SequenceNode {
		if len(value.Content) == 0 {
			*s = SourcesRootsConfig{}
			return nil
		}
		return fmt.Errorf("sources_roots must be a mapping, got sequence")
	}
	if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*s = SourcesRootsConfig{}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("sources_roots must be a mapping")
	}
	allowed := map[string]bool{
		"pi_root": true, "dsh_home": true, "dsh_homes": true,
		"agent_dump": true, "agent_dump_timeout_seconds": true,
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		key := value.Content[i].Value
		if !allowed[key] {
			return fmt.Errorf("field %s not found in type ingest.SourcesRootsConfig", key)
		}
	}
	type plain SourcesRootsConfig
	var decoded plain
	if err := value.Decode(&decoded); err != nil {
		return err
	}
	*s = SourcesRootsConfig(decoded)
	return nil
}

// ProcessConfig controls the central processing queue worker.
type ProcessConfig struct {
	Scheduled             bool `yaml:"scheduled,omitempty"`
	MaxAttempts           int  `yaml:"max_attempts,omitempty"`
	RetryBackoffSeconds   int  `yaml:"retry_backoff_seconds,omitempty"`
	StaleAfterMinutes     int  `yaml:"stale_after_minutes,omitempty"`
	FailedTagRetryMinutes int  `yaml:"failed_tag_retry_minutes,omitempty"`
}

// Config is the center-server ingest configuration after validation and path
// expansion. Processing fields are optional so ingest-only P3 configurations
// remain valid; process/run validate them before opening the vault app.
type Config struct {
	Schema          int                      `yaml:"schema"`
	DeviceID        string                   `yaml:"device_id"`
	DeviceName      string                   `yaml:"device_name,omitempty"`
	Timezone        string                   `yaml:"timezone"`
	ServeRoot       string                   `yaml:"serve_root"`
	StateDB         string                   `yaml:"state_db,omitempty"`
	ArchiveDir      string                   `yaml:"archive_dir,omitempty"`
	QuarantineDir   string                   `yaml:"quarantine_dir,omitempty"`
	WorkDir         string                   `yaml:"work_dir,omitempty"`
	Limits          LimitsConfig             `yaml:"limits,omitempty"`
	VaultRepo       string                   `yaml:"vault_repo,omitempty"`
	RawSessionsDir  string                   `yaml:"raw_sessions_dir,omitempty"`
	VocabPath       string                   `yaml:"vocab_path,omitempty"`
	RedactRulesPath string                   `yaml:"redact_rules_path,omitempty"`
	SourcesRoots    SourcesRootsConfig       `yaml:"sources_roots,omitempty"`
	Projects        []config.Project         `yaml:"projects,omitempty"`
	Git             config.GitConfig         `yaml:"git,omitempty"`
	TitleModel      config.TitleModelConfig  `yaml:"title_model,omitempty"`
	Taxonomy        config.TaxonomyConfig    `yaml:"taxonomy,omitempty"`
	Enhancement     config.EnhancementConfig `yaml:"enhancement,omitempty"`
	Schedule        config.ScheduleConfig    `yaml:"schedule,omitempty"`
	Activity        config.ActivityConfig    `yaml:"activity,omitempty"`
	Process         ProcessConfig            `yaml:"process,omitempty"`

	ConfigPath string         `yaml:"-"`
	Location   *time.Location `yaml:"-"`
}

// BundleLimits converts config limits into validated bundle protocol limits.
func (c Config) BundleLimits() bundle.Limits {
	defaults := bundle.DefaultLimits()
	l := defaults
	if c.Limits.MaxBundleBytes > 0 {
		l.MaxBundleBytes = c.Limits.MaxBundleBytes
	}
	if c.Limits.MaxUnpackedBytes > 0 {
		l.MaxUnpackedBytes = c.Limits.MaxUnpackedBytes
	}
	if c.Limits.MaxFileBytes > 0 {
		l.MaxFileBytes = c.Limits.MaxFileBytes
	}
	if c.Limits.MaxFiles > 0 {
		l.MaxFiles = c.Limits.MaxFiles
	}
	if c.Limits.ManifestMaxBytes > 0 {
		l.ManifestMaxBytes = c.Limits.ManifestMaxBytes
	}
	return l
}

// LoadConfig reads, validates and normalizes a center-server config file.
func LoadConfig(path string) (*Config, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("config path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	abs = filepath.Clean(abs)
	f, err := os.Open(abs)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat config: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config %q is not a regular file", abs)
	}
	if info.Size() > 1<<20 {
		return nil, errors.New("config exceeds 1 MiB")
	}
	dec := yaml.NewDecoder(bufio.NewReader(io.LimitReader(f, 1<<20+1)))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode config: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("decode config: multiple YAML documents are not supported")
		}
		return nil, fmt.Errorf("decode config: %w", err)
	}
	cfg.ConfigPath = abs
	if err := cfg.normalize(filepath.Dir(abs)); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) normalize(configDir string) error {
	if c.Schema != ConfigSchema {
		return fmt.Errorf("unsupported config schema %d (want %d)", c.Schema, ConfigSchema)
	}
	c.DeviceID = strings.TrimSpace(c.DeviceID)
	if err := bundle.ValidateDeviceID(c.DeviceID); err != nil {
		return fmt.Errorf("device_id: %w", err)
	}
	c.DeviceName = strings.TrimSpace(c.DeviceName)
	if c.DeviceName == "" {
		c.DeviceName = hostinfo.CurrentDisplayName()
	}
	c.Timezone = strings.TrimSpace(c.Timezone)
	if c.Timezone == "" {
		return errors.New("timezone is required")
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
	}
	c.Location = loc

	rawRoot := strings.TrimSpace(c.ServeRoot)
	if rawRoot == "" {
		return errors.New("serve_root is required")
	}
	serveRoot, err := resolvePath(rawRoot, configDir)
	if err != nil {
		return fmt.Errorf("serve_root: %w", err)
	}
	info, err := os.Lstat(serveRoot)
	if err != nil {
		return fmt.Errorf("serve_root: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("serve_root %q must be a directory (not a symlink)", serveRoot)
	}
	c.ServeRoot = serveRoot

	base := filepath.Dir(serveRoot)
	if strings.TrimSpace(c.ArchiveDir) == "" {
		c.ArchiveDir = filepath.Join(base, "archive")
	} else {
		c.ArchiveDir, err = resolvePath(c.ArchiveDir, configDir)
		if err != nil {
			return fmt.Errorf("archive_dir: %w", err)
		}
	}
	if strings.TrimSpace(c.QuarantineDir) == "" {
		c.QuarantineDir = filepath.Join(base, "quarantine")
	} else {
		c.QuarantineDir, err = resolvePath(c.QuarantineDir, configDir)
		if err != nil {
			return fmt.Errorf("quarantine_dir: %w", err)
		}
	}
	if strings.TrimSpace(c.WorkDir) == "" {
		c.WorkDir = filepath.Join(base, "work")
	} else {
		c.WorkDir, err = resolvePath(c.WorkDir, configDir)
		if err != nil {
			return fmt.Errorf("work_dir: %w", err)
		}
	}
	if strings.TrimSpace(c.StateDB) == "" {
		c.StateDB = filepath.Join(base, "state.db")
	} else {
		c.StateDB, err = resolvePath(c.StateDB, configDir)
		if err != nil {
			return fmt.Errorf("state_db: %w", err)
		}
	}
	statePaths := map[string]string{
		"archive_dir":    c.ArchiveDir,
		"quarantine_dir": c.QuarantineDir,
		"work_dir":       c.WorkDir,
		"state_db":       c.StateDB,
	}
	seen := map[string]string{}
	for name, p := range statePaths {
		if p == "" {
			return fmt.Errorf("%s must not be empty", name)
		}
		if p == serveRoot || pathInside(serveRoot, p) {
			return fmt.Errorf("%s %q must not be inside serve_root %q", name, p, serveRoot)
		}
		if other, ok := seen[p]; ok {
			return fmt.Errorf("%s and %s must differ", name, other)
		}
		seen[p] = name
	}

	if c.Limits.MaxBundleBytes < 0 || c.Limits.MaxUnpackedBytes < 0 || c.Limits.MaxFileBytes < 0 || c.Limits.MaxFiles < 0 || c.Limits.ManifestMaxBytes < 0 {
		return errors.New("limits must not be negative")
	}
	l := c.BundleLimits()
	if l.MaxFileBytes > l.MaxUnpackedBytes {
		return errors.New("max_file_bytes must not exceed max_unpacked_bytes")
	}
	if l.MaxBundleBytes <= 0 || l.MaxUnpackedBytes <= 0 || l.MaxFileBytes <= 0 || l.MaxFiles <= 0 || l.ManifestMaxBytes <= 0 {
		return errors.New("limits must be positive")
	}
	if err := c.normalizeProcessing(configDir); err != nil {
		return err
	}
	return nil
}

func (c *Config) normalizeProcessing(configDir string) error {
	var err error
	if c.VaultRepo = strings.TrimSpace(c.VaultRepo); c.VaultRepo != "" {
		c.VaultRepo, err = resolvePath(c.VaultRepo, configDir)
		if err != nil {
			return fmt.Errorf("vault_repo: %w", err)
		}
	}
	c.RawSessionsDir = strings.TrimSpace(c.RawSessionsDir)
	if strings.TrimSpace(c.VocabPath) != "" {
		c.VocabPath, err = resolvePath(c.VocabPath, configDir)
		if err != nil {
			return fmt.Errorf("vocab_path: %w", err)
		}
	}
	if strings.TrimSpace(c.RedactRulesPath) != "" {
		c.RedactRulesPath, err = resolvePath(c.RedactRulesPath, configDir)
		if err != nil {
			return fmt.Errorf("redact_rules_path: %w", err)
		}
	}
	for name, raw := range map[string]*string{
		"pi_root": &c.SourcesRoots.PiRoot, "dsh_home": &c.SourcesRoots.DshHome, "agent_dump": &c.SourcesRoots.AgentDump,
	} {
		*raw = strings.TrimSpace(*raw)
		if *raw != "" {
			*raw, err = resolvePath(*raw, configDir)
			if err != nil {
				return fmt.Errorf("sources_roots.%s: %w", name, err)
			}
		}
	}
	for i := range c.SourcesRoots.DshHomes {
		c.SourcesRoots.DshHomes[i] = strings.TrimSpace(c.SourcesRoots.DshHomes[i])
		if c.SourcesRoots.DshHomes[i] != "" {
			c.SourcesRoots.DshHomes[i], err = resolvePath(c.SourcesRoots.DshHomes[i], configDir)
			if err != nil {
				return fmt.Errorf("sources_roots.dsh_homes[%d]: %w", i, err)
			}
		}
	}
	for i := range c.Projects {
		p := &c.Projects[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Path = strings.TrimSpace(p.Path)
		p.ProjectNote = strings.TrimSpace(p.ProjectNote)
		if p.Path != "" && !filepath.IsAbs(p.Path) {
			p.Path, err = resolvePath(p.Path, configDir)
			if err != nil {
				return fmt.Errorf("projects[%d].path: %w", i, err)
			}
		}
	}
	if err := c.Taxonomy.Validate(c.TitleModel); err != nil {
		return err
	}
	if c.Process.MaxAttempts < 0 || c.Process.RetryBackoffSeconds < 0 || c.Process.StaleAfterMinutes < 0 || c.Process.FailedTagRetryMinutes < 0 {
		return errors.New("process settings must not be negative")
	}
	if c.Process.MaxAttempts == 0 {
		c.Process.MaxAttempts = 3
	}
	if c.Process.RetryBackoffSeconds == 0 {
		c.Process.RetryBackoffSeconds = 30
	}
	if c.Process.StaleAfterMinutes == 0 {
		c.Process.StaleAfterMinutes = 30
	}
	if c.Process.FailedTagRetryMinutes == 0 {
		c.Process.FailedTagRetryMinutes = 30
	}
	return nil
}

func resolvePath(raw, base string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("path is empty")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	} else if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func pathInside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
