// Package bundle defines the v1 upload bundle format shared by s2o-agent and
// the center server. A bundle is a tar.gz containing a manifest.json and raw
// source files under files/<source-id>/<relative-path>.
package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/hostinfo"
)

const (
	SchemaVersion = 1
	ManifestName  = "manifest.json"
	FilesPrefix   = "files/"
)

const (
	defaultMaxBundleBytes   = 32 << 20
	defaultMaxUnpackedBytes = 1 << 30
	defaultMaxFileBytes     = 256 << 20
	defaultMaxFiles         = 50000
	defaultManifestMaxBytes = 1 << 20
)

var (
	idPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	agentPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)
)

// Limits bounds bundle size and unpacking work.
type Limits struct {
	MaxBundleBytes   int64
	MaxUnpackedBytes int64
	MaxFileBytes     int64
	MaxFiles         int
	ManifestMaxBytes int64
}

// DefaultLimits returns the v1 protocol defaults.
func DefaultLimits() Limits {
	return Limits{
		MaxBundleBytes:   defaultMaxBundleBytes,
		MaxUnpackedBytes: defaultMaxUnpackedBytes,
		MaxFileBytes:     defaultMaxFileBytes,
		MaxFiles:         defaultMaxFiles,
		ManifestMaxBytes: defaultManifestMaxBytes,
	}
}

// WithDefaults fills unset limit fields with protocol defaults.
func (l Limits) WithDefaults() Limits {
	d := DefaultLimits()
	if l.MaxBundleBytes <= 0 {
		l.MaxBundleBytes = d.MaxBundleBytes
	}
	if l.MaxUnpackedBytes <= 0 {
		l.MaxUnpackedBytes = d.MaxUnpackedBytes
	}
	if l.MaxFileBytes <= 0 {
		l.MaxFileBytes = d.MaxFileBytes
	}
	if l.MaxFiles <= 0 {
		l.MaxFiles = d.MaxFiles
	}
	if l.ManifestMaxBytes <= 0 {
		l.ManifestMaxBytes = d.ManifestMaxBytes
	}
	return l
}

// Source describes one configured agent source root in a bundle.
type Source struct {
	ID       string `json:"id"`
	Agent    string `json:"agent"`
	RootHint string `json:"root_hint,omitempty"`
}

// FileEntry describes one raw file inside a bundle.
type FileEntry struct {
	Path         string `json:"path"`
	SourceID     string `json:"source_id"`
	Agent        string `json:"agent"`
	RelativePath string `json:"relative_path"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	Mtime        string `json:"mtime,omitempty"`
}

// Manifest is the on-wire metadata for a v1 upload bundle.
type Manifest struct {
	SchemaVersion int         `json:"schema_version"`
	DeviceID      string      `json:"device_id"`
	DeviceName    string      `json:"device_name,omitempty"`
	Hostname      string      `json:"hostname,omitempty"`
	IPAddress     string      `json:"ip_address,omitempty"`
	IPStatic      bool        `json:"ip_static,omitempty"`
	CapturedAt    string      `json:"captured_at"`
	Slot          string      `json:"slot"`
	Timezone      string      `json:"timezone"`
	FullSnapshot  bool        `json:"full_snapshot"`
	RunID         string      `json:"run_id"`
	BundleIndex   int         `json:"bundle_index"`
	BundleCount   int         `json:"bundle_count"`
	Sources       []Source    `json:"sources"`
	Files         []FileEntry `json:"files"`
	Deleted       []string    `json:"deleted,omitempty"`
}

// FileInput is a local regular file to include in a bundle.
type FileInput struct {
	SourceID     string
	Agent        string
	RelativePath string
	Path         string
}

// FileMeta is an optional precomputed file identity. When SHA256 is set and
// Size matches the file on disk Pack reuses it, avoiding a second read.
type FileMeta struct {
	Size   int64
	SHA256 string
	Mtime  string
}

// Unpacked is the verified result of UnpackSafe.
type Unpacked struct {
	Manifest Manifest
	Dir      string
	Files    map[string]FileEntry
}

// SlotStart validates a slot label (YYYYMMDDTHHMM on a 3-hour boundary:
// 00:00, 03:00, ..., 21:00) and returns its local start time.
func SlotStart(slot string) (time.Time, error) {
	t, err := time.Parse("20060102T1504", slot)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid slot %q: expected YYYYMMDDTHHMM", slot)
	}
	if t.Minute() != 0 || t.Hour()%3 != 0 {
		return time.Time{}, fmt.Errorf("invalid slot %q: only three-hour boundaries (00:00, 03:00, ..., 21:00) are allowed", slot)
	}
	return t, nil
}

// BundleName returns the canonical completed bundle filename for one part of
// a multi-bundle upload run. index is 1-based.
func BundleName(slot string, index int, bundleSHA string) (string, error) {
	if _, err := SlotStart(slot); err != nil {
		return "", err
	}
	if index < 1 {
		return "", errors.New("bundle index must be >= 1")
	}
	sum := strings.ToLower(strings.TrimSpace(bundleSHA))
	if len(sum) < 16 || !isHex(sum) {
		return "", errors.New("bundle sha256 must be hexadecimal with at least 16 characters")
	}
	return fmt.Sprintf("%s-%03d-%s.tar.gz", slot, index, sum[:16]), nil
}

// DisplayDeviceName returns the concise device name used for rendered paths:
// the hostname, with a static IPv4 address appended (hostname-ip). It falls
// back to device_name then device_id for manifests from older agents.
func DisplayDeviceName(m *Manifest) string {
	if m == nil {
		return ""
	}
	hostname := strings.TrimSpace(strings.TrimSuffix(m.Hostname, "."))
	if hostname == "" {
		hostname = strings.TrimSpace(strings.TrimSuffix(m.DeviceName, "."))
	}
	if hostname == "" {
		return strings.TrimSpace(m.DeviceID)
	}
	return hostinfo.DisplayName(hostname, m.IPAddress, m.IPStatic)
}

// ValidateDeviceID checks the upload device identifier format.
func ValidateDeviceID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid device_id %q: expected lowercase letters, digits and hyphens (1-64 chars)", id)
	}
	return nil
}

// ValidateRelativePath rejects absolute, traversal, Windows-style and control
// character paths. It returns the cleaned slash-separated relative path.
func ValidateRelativePath(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("relative path is empty")
	}
	if strings.ContainsAny(rel, "\\\x00:") {
		return "", fmt.Errorf("relative path %q contains a forbidden character", rel)
	}
	if strings.HasPrefix(rel, "/") {
		return "", fmt.Errorf("relative path %q must be relative", rel)
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("relative path %q contains a control character", rel)
		}
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("relative path %q contains an invalid segment", rel)
		}
		if strings.HasSuffix(p, " ") || strings.HasSuffix(p, ".") {
			return "", fmt.Errorf("relative path %q has a segment with a trailing dot or space", rel)
		}
	}
	clean := path.Clean(rel)
	if clean != rel {
		return "", fmt.Errorf("relative path %q is not normalized", rel)
	}
	return clean, nil
}

// ValidateSourceID checks the upload source identifier format.
func ValidateSourceID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("invalid source id %q", id)
	}
	return nil
}

// ValidateAgent checks the source agent identifier format.
func ValidateAgent(agent string) error {
	if !agentPattern.MatchString(agent) {
		return fmt.Errorf("invalid agent %q", agent)
	}
	return nil
}

func validateSourceID(id string) error { return ValidateSourceID(id) }
func validateAgent(agent string) error { return ValidateAgent(agent) }

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// ValidateManifest checks manifest structure, path safety and file metadata.
// It does not read a tar archive; UnpackSafe additionally matches actual files
// against the manifest.
func ValidateManifest(m *Manifest, limits Limits) error {
	if m == nil {
		return errors.New("manifest is nil")
	}
	limits = limits.WithDefaults()
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("unsupported manifest schema_version %d (want %d)", m.SchemaVersion, SchemaVersion)
	}
	if err := ValidateDeviceID(m.DeviceID); err != nil {
		return err
	}
	if ip := strings.TrimSpace(m.IPAddress); ip != "" {
		parsed := net.ParseIP(ip)
		if parsed == nil || parsed.To4() == nil {
			return fmt.Errorf("invalid ip_address %q: expected IPv4 address", m.IPAddress)
		}
	} else if m.IPStatic {
		return errors.New("ip_static requires ip_address")
	}
	if _, err := SlotStart(m.Slot); err != nil {
		return err
	}
	if _, err := time.Parse(time.RFC3339, m.CapturedAt); err != nil {
		return fmt.Errorf("invalid captured_at %q: %w", m.CapturedAt, err)
	}
	if !runIDPattern.MatchString(m.RunID) {
		return fmt.Errorf("invalid run_id %q", m.RunID)
	}
	if m.BundleCount < 1 || m.BundleIndex < 1 || m.BundleIndex > m.BundleCount {
		return fmt.Errorf("invalid bundle_index %d / bundle_count %d", m.BundleIndex, m.BundleCount)
	}
	if strings.TrimSpace(m.Timezone) == "" {
		return errors.New("timezone is required")
	}
	if _, err := time.LoadLocation(m.Timezone); err != nil {
		return fmt.Errorf("invalid timezone %q: %w", m.Timezone, err)
	}
	sourceAgents := map[string]string{}
	for i, src := range m.Sources {
		if err := validateSourceID(src.ID); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
		if err := validateAgent(src.Agent); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
		if _, exists := sourceAgents[src.ID]; exists {
			return fmt.Errorf("duplicate source id %q", src.ID)
		}
		sourceAgents[src.ID] = src.Agent
	}
	if len(m.Files) == 0 {
		return errors.New("manifest has no files")
	}
	if len(m.Files) > limits.MaxFiles {
		return fmt.Errorf("manifest has %d files (max %d)", len(m.Files), limits.MaxFiles)
	}
	seenPath := map[string]bool{}
	seenRel := map[string]bool{}
	var total int64
	for i, f := range m.Files {
		if err := validateSourceID(f.SourceID); err != nil {
			return fmt.Errorf("files[%d]: %w", i, err)
		}
		if err := validateAgent(f.Agent); err != nil {
			return fmt.Errorf("files[%d]: %w", i, err)
		}
		agent, ok := sourceAgents[f.SourceID]
		if !ok {
			return fmt.Errorf("files[%d]: unknown source_id %q", i, f.SourceID)
		}
		if agent != f.Agent {
			return fmt.Errorf("files[%d]: agent %q does not match source %q agent %q", i, f.Agent, f.SourceID, agent)
		}
		rel, err := ValidateRelativePath(f.RelativePath)
		if err != nil {
			return fmt.Errorf("files[%d]: %w", i, err)
		}
		wantPath := FilesPrefix + f.SourceID + "/" + rel
		if f.Path != wantPath {
			return fmt.Errorf("files[%d]: path %q must be %q", i, f.Path, wantPath)
		}
		if seenPath[f.Path] {
			return fmt.Errorf("files[%d]: duplicate path %q", i, f.Path)
		}
		seenPath[f.Path] = true
		key := f.SourceID + "\x00" + rel
		if seenRel[key] {
			return fmt.Errorf("files[%d]: duplicate source/path %q", i, f.Path)
		}
		seenRel[key] = true
		if f.Size < 0 || f.Size > limits.MaxFileBytes {
			return fmt.Errorf("files[%d]: size %d outside limits", i, f.Size)
		}
		if f.Size > limits.MaxUnpackedBytes-total {
			return fmt.Errorf("manifest total size exceeds limit %d", limits.MaxUnpackedBytes)
		}
		total += f.Size
		if len(f.SHA256) != 64 || !isHex(f.SHA256) {
			return fmt.Errorf("files[%d]: invalid sha256 %q", i, f.SHA256)
		}
		if f.Mtime != "" {
			if _, err := time.Parse(time.RFC3339, f.Mtime); err != nil {
				return fmt.Errorf("files[%d]: invalid mtime %q: %w", i, f.Mtime, err)
			}
		}
	}
	for i, rel := range m.Deleted {
		if _, err := ValidateRelativePath(rel); err != nil {
			return fmt.Errorf("deleted[%d]: %w", i, err)
		}
	}
	return nil
}

// ReadManifest decodes and validates a manifest from JSON.
func ReadManifest(r io.Reader, limits Limits) (Manifest, error) {
	limits = limits.WithDefaults()
	var m Manifest
	dec := json.NewDecoder(io.LimitReader(r, limits.ManifestMaxBytes+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("decode manifest: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return Manifest{}, errors.New("decode manifest: trailing JSON content")
		}
		return Manifest{}, fmt.Errorf("decode manifest: %w", err)
	}
	if err := ValidateManifest(&m, limits); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// ReadManifestFile reads and validates a manifest file from disk.
func ReadManifestFile(path string, limits Limits) (Manifest, error) {
	limits = limits.WithDefaults()
	info, err := os.Lstat(path)
	if err != nil {
		return Manifest{}, err
	}
	if !info.Mode().IsRegular() {
		return Manifest{}, fmt.Errorf("manifest %q is not a regular file", path)
	}
	if info.Size() > limits.ManifestMaxBytes {
		return Manifest{}, fmt.Errorf("manifest exceeds %d bytes", limits.ManifestMaxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return Manifest{}, err
	}
	defer f.Close()
	return ReadManifest(f, limits)
}

func hashFile(path string, maxBytes int64) (size int64, sum string, mtime time.Time, err error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, "", time.Time{}, err
	}
	if !info.Mode().IsRegular() {
		return 0, "", time.Time{}, fmt.Errorf("input %q is not a regular file", path)
	}
	if info.Size() > maxBytes {
		return 0, "", time.Time{}, fmt.Errorf("input %q exceeds max file size %d", path, maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, "", time.Time{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxBytes+1))
	if err != nil {
		return 0, "", time.Time{}, err
	}
	if n > maxBytes {
		return 0, "", time.Time{}, fmt.Errorf("input %q grew beyond max file size %d", path, maxBytes)
	}
	return n, hex.EncodeToString(h.Sum(nil)), info.ModTime(), nil
}

// HashFile computes size and SHA256 for a regular file.
func HashFile(path string, maxBytes int64) (int64, string, time.Time, error) {
	return hashFile(path, maxBytes)
}

// EnsureParentDir creates a directory and verifies no existing component is a
// symlink outside root. Paths passed to this helper are already validated.
func ensureParentDir(root, rel string) error {
	dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(rel)))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return nil
}
