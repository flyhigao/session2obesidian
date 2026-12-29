package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ErrBundleTooLarge is returned when compressed bundle bytes exceed the limit.
var ErrBundleTooLarge = errors.New("bundle exceeds max compressed size")

type maxReader struct {
	r         io.Reader
	remaining int64
	exceeded  bool
}

func (m *maxReader) Read(p []byte) (int, error) {
	if m.remaining < 0 {
		m.exceeded = true
		return 0, ErrBundleTooLarge
	}
	if int64(len(p)) > m.remaining+1 {
		p = p[:m.remaining+1]
	}
	n, err := m.r.Read(p)
	if n > 0 {
		m.remaining -= int64(n)
		if m.remaining < 0 {
			m.exceeded = true
			return 0, ErrBundleTooLarge
		}
	}
	return n, err
}

func validateArchiveName(name string, isDir bool) (string, error) {
	if name == "" {
		return "", errors.New("empty archive entry name")
	}
	if strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00:") {
		return "", fmt.Errorf("unsafe archive entry name %q", name)
	}
	if isDir {
		name = strings.TrimSuffix(name, "/")
	} else if strings.HasSuffix(name, "/") {
		return "", fmt.Errorf("regular file entry %q has trailing slash", name)
	}
	clean, err := ValidateRelativePath(name)
	if err != nil {
		return "", fmt.Errorf("unsafe archive entry %q: %w", name, err)
	}
	if clean != name {
		return "", fmt.Errorf("non-normalized archive entry %q", name)
	}
	return clean, nil
}

// UnpackSafe validates and extracts a bundle into dst. dst must be an empty
// directory (or not exist), and must be controlled by the caller (normally
// os.MkdirTemp). All archive entries are checked for traversal, links, size
// and manifest consistency before UnpackSafe returns success.
func UnpackSafe(r io.Reader, dst string, limits Limits) (Unpacked, error) {
	if r == nil {
		return Unpacked{}, errors.New("bundle reader is nil")
	}
	if strings.TrimSpace(dst) == "" {
		return Unpacked{}, errors.New("destination directory is empty")
	}
	limits = limits.WithDefaults()
	info, err := os.Lstat(dst)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return Unpacked{}, err
		}
	case err != nil:
		return Unpacked{}, err
	case !info.IsDir():
		return Unpacked{}, fmt.Errorf("destination %q is not a directory", dst)
	default:
		entries, err := os.ReadDir(dst)
		if err != nil {
			return Unpacked{}, err
		}
		if len(entries) != 0 {
			return Unpacked{}, fmt.Errorf("destination %q is not empty", dst)
		}
	}

	mr := &maxReader{r: r, remaining: limits.MaxBundleBytes}
	gz, err := gzip.NewReader(mr)
	if err != nil {
		return Unpacked{}, fmt.Errorf("open gzip: %w", err)
	}
	tr := tar.NewReader(gz)

	type actualFile struct {
		size int64
		sum  string
	}
	actual := map[string]actualFile{}
	seen := map[string]bool{}
	var manifest Manifest
	manifestSeen := false
	manifestBytes := int64(0)
	fileCount := 0
	total := int64(0)
	entryCount := 0
	maxEntries := limits.MaxFiles*2 + 1024

	fail := func(err error) (Unpacked, error) {
		_ = gz.Close()
		if mr.exceeded || errors.Is(err, ErrBundleTooLarge) {
			return Unpacked{}, ErrBundleTooLarge
		}
		return Unpacked{}, err
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(fmt.Errorf("read tar: %w", err))
		}
		entryCount++
		if entryCount > maxEntries {
			return fail(fmt.Errorf("archive has too many entries (max %d)", maxEntries))
		}
		isDir := hdr.Typeflag == tar.TypeDir
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA && hdr.Typeflag != tar.TypeDir {
			return fail(fmt.Errorf("archive entry %q has unsupported type %d", hdr.Name, hdr.Typeflag))
		}
		name, err := validateArchiveName(hdr.Name, isDir)
		if err != nil {
			return fail(err)
		}
		if isDir {
			continue
		}
		if seen[name] {
			return fail(fmt.Errorf("duplicate archive entry %q", name))
		}
		seen[name] = true
		if hdr.Size < 0 {
			return fail(fmt.Errorf("archive entry %q has negative size", name))
		}
		full, err := safeJoin(dst, name)
		if err != nil {
			return fail(err)
		}
		if name == ManifestName {
			if manifestSeen {
				return fail(errors.New("duplicate manifest.json"))
			}
			if hdr.Size > limits.ManifestMaxBytes {
				return fail(fmt.Errorf("manifest.json exceeds %d bytes", limits.ManifestMaxBytes))
			}
			data, err := io.ReadAll(io.LimitReader(tr, limits.ManifestMaxBytes+1))
			if err != nil {
				return fail(fmt.Errorf("read manifest.json: %w", err))
			}
			if int64(len(data)) > limits.ManifestMaxBytes {
				return fail(fmt.Errorf("manifest.json exceeds %d bytes", limits.ManifestMaxBytes))
			}
			manifestBytes = int64(len(data))
			if err := os.WriteFile(full, data, 0o600); err != nil {
				return fail(err)
			}
			m, err := ReadManifest(bytes.NewReader(data), limits)
			if err != nil {
				return fail(err)
			}
			manifest = m
			manifestSeen = true
			continue
		}
		if !strings.HasPrefix(name, FilesPrefix) {
			return fail(fmt.Errorf("unexpected archive entry %q", name))
		}
		fileCount++
		if fileCount > limits.MaxFiles {
			return fail(fmt.Errorf("archive has too many files (max %d)", limits.MaxFiles))
		}
		if hdr.Size > limits.MaxFileBytes {
			return fail(fmt.Errorf("archive file %q exceeds max file size %d", name, limits.MaxFileBytes))
		}
		if hdr.Size > limits.MaxUnpackedBytes-total {
			return fail(fmt.Errorf("archive exceeds max unpacked size %d", limits.MaxUnpackedBytes))
		}
		if err := ensureParentDir(dst, name); err != nil {
			return fail(err)
		}
		f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return fail(err)
		}
		h := sha256.New()
		n, copyErr := io.CopyN(io.MultiWriter(f, h), tr, hdr.Size)
		closeErr := f.Close()
		if copyErr != nil {
			return fail(fmt.Errorf("extract %q: %w", name, copyErr))
		}
		if closeErr != nil {
			return fail(closeErr)
		}
		if n != hdr.Size {
			return fail(fmt.Errorf("extract %q: short read", name))
		}
		total += n
		actual[name] = actualFile{size: n, sum: hex.EncodeToString(h.Sum(nil))}
	}
	if mr.exceeded {
		return fail(ErrBundleTooLarge)
	}
	if err := gz.Close(); err != nil {
		return fail(fmt.Errorf("close gzip: %w", err))
	}
	if !manifestSeen {
		return Unpacked{}, errors.New("bundle is missing manifest.json")
	}
	if len(manifest.Files) > limits.MaxFiles {
		return Unpacked{}, fmt.Errorf("manifest has too many files (max %d)", limits.MaxFiles)
	}
	// The manifest itself counts toward the unpacked total as well.
	if manifestBytes > limits.MaxUnpackedBytes-total {
		return Unpacked{}, fmt.Errorf("archive exceeds max unpacked size %d", limits.MaxUnpackedBytes)
	}
	if len(actual) != len(manifest.Files) {
		return Unpacked{}, fmt.Errorf("manifest lists %d files but archive contains %d", len(manifest.Files), len(actual))
	}
	files := make(map[string]FileEntry, len(manifest.Files))
	for _, entry := range manifest.Files {
		got, ok := actual[entry.Path]
		if !ok {
			return Unpacked{}, fmt.Errorf("manifest file %q is missing from archive", entry.Path)
		}
		if got.size != entry.Size {
			return Unpacked{}, fmt.Errorf("file %q size mismatch: manifest %d, archive %d", entry.Path, entry.Size, got.size)
		}
		if !strings.EqualFold(got.sum, entry.SHA256) {
			return Unpacked{}, fmt.Errorf("file %q sha256 mismatch: manifest %s, archive %s", entry.Path, entry.SHA256, got.sum)
		}
		files[entry.Path] = entry
	}
	return Unpacked{Manifest: manifest, Dir: dst, Files: files}, nil
}

func safeJoin(root, name string) (string, error) {
	if _, err := ValidateRelativePath(name); err != nil {
		return "", err
	}
	full := filepath.Join(root, filepath.FromSlash(name))
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("archive entry %q escapes destination", name)
	}
	return full, nil
}
