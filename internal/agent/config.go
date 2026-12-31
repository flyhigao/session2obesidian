// Package agent implements the cross-platform s2o-agent: it scans configured
// raw source roots, packs changed files into one or more <=32 MiB bundles and
// uploads them to the center server's WebDAV inbox.
package agent

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/hostinfo"
)

// ConfigSchema is the supported s2o-agent configuration schema version.
const ConfigSchema = 1

// Config is the s2o-agent YAML configuration after validation and path
// expansion.
type Config struct {
	Schema              int            `yaml:"schema"`
	DeviceID            string         `yaml:"device_id"`
	DeviceName          string         `yaml:"device_name,omitempty"`
	Timezone            string         `yaml:"timezone"`
	WebDAVURL           string         `yaml:"webdav_url"`
	Username            string         `yaml:"username"`
	TokenEnv            string         `yaml:"token_env,omitempty"`
	TokenFile           string         `yaml:"token_file,omitempty"`
	StateFile           string         `yaml:"state_file,omitempty"`
	CacheDir            string         `yaml:"cache_dir,omitempty"`
	MaxBundleBytes      int64          `yaml:"max_bundle_bytes,omitempty"`
	UploadIntervalHours int            `yaml:"upload_interval_hours,omitempty"`
	Sources             []SourceConfig `yaml:"sources"`

	// ConfigPath is the absolute path to the loaded config file.
	ConfigPath string `yaml:"-"`
	// Location is the loaded timezone.
	Location *time.Location `yaml:"-"`
}

// UploadInterval returns the configured upload slot interval in hours,
// defaulting to DefaultUploadIntervalHours when unset.
func (c *Config) UploadInterval() int {
	if c == nil || c.UploadIntervalHours <= 0 {
		return DefaultUploadIntervalHours
	}
	return c.UploadIntervalHours
}

// DisplayName returns the configured device name, or the detected
// hostname[-ip] when device_name is omitted.
func (c *Config) DisplayName() string {
	if c == nil {
		return ""
	}
	if name := strings.TrimSpace(c.DeviceName); name != "" {
		return name
	}
	return hostinfo.CurrentDisplayName()
}

// SourceConfig describes one allowed raw source root.
type SourceConfig struct {
	ID       string `yaml:"id"`
	Agent    string `yaml:"agent"`
	Root     string `yaml:"root"`
	RootHint string `yaml:"-"`
}

// LoadConfig reads, validates and normalizes an agent config file. Relative
// paths are resolved against the config file directory; ~ is expanded to the
// current user's home directory.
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
	base := filepath.Dir(abs)
	if err := cfg.normalize(base); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) normalize(configDir string) error {
	if c.Schema != ConfigSchema {
		return fmt.Errorf("unsupported config schema %d (want %d)", c.Schema, ConfigSchema)
	}
	if err := bundle.ValidateDeviceID(c.DeviceID); err != nil {
		return err
	}
	c.DeviceName = strings.TrimSpace(c.DeviceName)
	c.Timezone = strings.TrimSpace(c.Timezone)
	if c.Timezone == "" {
		return errors.New("timezone is required")
	}
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return fmt.Errorf("invalid timezone %q: %w", c.Timezone, err)
	}
	c.Location = loc

	c.WebDAVURL = strings.TrimSpace(c.WebDAVURL)
	u, err := url.Parse(c.WebDAVURL)
	if err != nil {
		return fmt.Errorf("invalid webdav_url: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("invalid webdav_url scheme %q: expected https", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("webdav_url must include a host")
	}
	if u.User != nil {
		return errors.New("webdav_url must not contain credentials; use username and token_env/token_file")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("webdav_url must not contain a query or fragment")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return errors.New("webdav_url must use https except for loopback test servers")
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	c.WebDAVURL = u.String()

	c.Username = strings.TrimSpace(c.Username)
	if c.Username == "" {
		return errors.New("username is required")
	}
	c.TokenEnv = strings.TrimSpace(c.TokenEnv)
	c.TokenFile = strings.TrimSpace(c.TokenFile)
	if (c.TokenEnv == "") == (c.TokenFile == "") {
		return errors.New("exactly one of token_env or token_file must be set")
	}
	if c.TokenFile != "" {
		p, err := resolvePath(c.TokenFile, configDir)
		if err != nil {
			return fmt.Errorf("token_file: %w", err)
		}
		c.TokenFile = p
	}

	if c.StateFile == "" {
		dir, err := defaultStateDir()
		if err != nil {
			return err
		}
		c.StateFile = filepath.Join(dir, "state.json")
		c.CacheDir = filepath.Join(dir, "bundles")
	} else {
		p, err := resolvePath(c.StateFile, configDir)
		if err != nil {
			return fmt.Errorf("state_file: %w", err)
		}
		c.StateFile = p
		if c.CacheDir == "" {
			c.CacheDir = filepath.Join(filepath.Dir(c.StateFile), "bundles")
		}
	}
	if c.CacheDir != "" {
		p, err := resolvePath(c.CacheDir, configDir)
		if err != nil {
			return fmt.Errorf("cache_dir: %w", err)
		}
		c.CacheDir = p
	}
	if c.StateFile == "" || c.CacheDir == "" {
		return errors.New("state_file and cache_dir must not be empty")
	}
	if filepath.Clean(c.StateFile) == filepath.Clean(c.CacheDir) {
		return errors.New("state_file and cache_dir must differ")
	}
	limits := bundle.DefaultLimits()
	if c.MaxBundleBytes == 0 {
		c.MaxBundleBytes = limits.MaxBundleBytes
	}
	if c.MaxBundleBytes < 0 {
		return errors.New("max_bundle_bytes must be positive")
	}
	if c.MaxBundleBytes > limits.MaxBundleBytes {
		return fmt.Errorf("max_bundle_bytes %d exceeds protocol maximum %d (32 MiB)", c.MaxBundleBytes, limits.MaxBundleBytes)
	}
	if c.UploadIntervalHours == 0 {
		c.UploadIntervalHours = DefaultUploadIntervalHours
	}
	if c.UploadIntervalHours < 1 || c.UploadIntervalHours > 24 || 24%c.UploadIntervalHours != 0 {
		return fmt.Errorf("upload_interval_hours must be a divisor of 24 between 1 and 24, got %d", c.UploadIntervalHours)
	}

	if len(c.Sources) == 0 {
		return errors.New("at least one source is required")
	}
	if len(c.Sources) > 1000 {
		return errors.New("too many sources (max 1000)")
	}
	seenIDs := map[string]bool{}
	for i := range c.Sources {
		src := &c.Sources[i]
		src.ID = strings.TrimSpace(src.ID)
		src.Agent = strings.TrimSpace(src.Agent)
		rawRoot := strings.TrimSpace(src.Root)
		if err := bundle.ValidateSourceID(src.ID); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
		if err := bundle.ValidateAgent(src.Agent); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
		if seenIDs[src.ID] {
			return fmt.Errorf("sources[%d]: duplicate id %q", i, src.ID)
		}
		seenIDs[src.ID] = true
		if rawRoot == "" {
			return fmt.Errorf("sources[%d]: root is required", i)
		}
		root, err := resolvePath(rawRoot, configDir)
		if err != nil {
			return fmt.Errorf("sources[%d]: root: %w", i, err)
		}
		src.Root = root
		if strings.HasPrefix(rawRoot, "~") {
			src.RootHint = rawRoot
		}
		info, err := os.Lstat(root)
		if err != nil {
			return fmt.Errorf("sources[%d]: root %q: %w", i, root, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("sources[%d]: root %q must not be a symlink", i, root)
		}
		if !info.IsDir() {
			return fmt.Errorf("sources[%d]: root %q is not a directory", i, root)
		}
		if pathWithin(root, c.StateFile) {
			return fmt.Errorf("state_file %q must not be inside source root %q", c.StateFile, root)
		}
		if pathWithin(root, c.CacheDir) {
			return fmt.Errorf("cache_dir %q must not be inside source root %q", c.CacheDir, root)
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func defaultStateDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("determine user config directory: %w", err)
	}
	return filepath.Join(dir, "s2o-agent"), nil
}

func resolvePath(p, baseDir string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("path is empty")
	}
	home, homeErr := os.UserHomeDir()
	if p == "~" {
		if homeErr != nil {
			return "", fmt.Errorf("determine home directory: %w", homeErr)
		}
		return filepath.Clean(home), nil
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if homeErr != nil {
			return "", fmt.Errorf("determine home directory: %w", homeErr)
		}
		p = filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

// pathWithin reports whether target is root or inside root.
func pathWithin(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// ResolveToken returns the WebDAV token from token_env or token_file. It never
// logs or includes the token value in errors.
func (c *Config) ResolveToken() (string, string, error) {
	if c.TokenEnv != "" {
		v := strings.TrimSpace(os.Getenv(c.TokenEnv))
		if v == "" {
			return "", "env:" + c.TokenEnv, fmt.Errorf("environment variable %s is empty", c.TokenEnv)
		}
		return v, "env:" + c.TokenEnv, nil
	}
	info, err := os.Lstat(c.TokenFile)
	if err != nil {
		return "", "file:" + c.TokenFile, fmt.Errorf("token_file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", "file:" + c.TokenFile, errors.New("token_file must be a regular file (symlinks rejected)")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return "", "file:" + c.TokenFile, fmt.Errorf("token_file permissions %04o are too open; use 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(c.TokenFile)
	if err != nil {
		return "", "file:" + c.TokenFile, fmt.Errorf("read token_file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", "file:" + c.TokenFile, errors.New("token_file is empty")
	}
	// Reject multi-line token files so a malformed file cannot inject headers.
	if strings.ContainsAny(token, "\r\n") {
		return "", "file:" + c.TokenFile, errors.New("token_file must contain a single line")
	}
	return token, "file:" + c.TokenFile, nil
}
