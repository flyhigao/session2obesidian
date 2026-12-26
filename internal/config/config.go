package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const Schema = 1

type SourceConfig struct {
	PiRoot                  string   `yaml:"pi_root" json:"pi_root"`
	DshHome                 string   `yaml:"dsh_home" json:"dsh_home"`
	DshHomes                []string `yaml:"dsh_homes,omitempty" json:"dsh_homes,omitempty"`
	AgentDump               string   `yaml:"agent_dump" json:"agent_dump"`
	AgentDumpTimeoutSeconds int      `yaml:"agent_dump_timeout_seconds,omitempty" json:"agent_dump_timeout_seconds,omitempty"`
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

type GitConfig struct {
	Remote    string `yaml:"remote,omitempty" json:"remote,omitempty"`
	Branch    string `yaml:"branch,omitempty" json:"branch,omitempty"`
	UserName  string `yaml:"user_name,omitempty" json:"user_name,omitempty"`
	UserEmail string `yaml:"user_email,omitempty" json:"user_email,omitempty"`
}

type Config struct {
	Schema         int          `yaml:"schema" json:"schema"`
	DeviceID       string       `yaml:"device_id" json:"device_id"`
	DeviceName     string       `yaml:"device_name" json:"device_name"`
	Timezone       string       `yaml:"timezone" json:"timezone"`
	VaultRepo      string       `yaml:"vault_repo" json:"vault_repo"`
	RawSessionsDir string       `yaml:"raw_sessions_dir" json:"raw_sessions_dir"`
	AttachmentsDir string       `yaml:"attachments_dir,omitempty" json:"attachments_dir,omitempty"`
	VocabPath      string       `yaml:"vocab_path" json:"vocab_path"`
	Sources        SourceConfig `yaml:"sources" json:"sources"`
	Projects       []Project    `yaml:"projects" json:"projects"`
	Git            GitConfig    `yaml:"git" json:"git"`
	ConfigDir      string       `yaml:"-" json:"-"`
	Path           string       `yaml:"-" json:"-"`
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
