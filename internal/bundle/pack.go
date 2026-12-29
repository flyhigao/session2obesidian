package bundle

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"
)

// Pack hashes inputs, builds the manifest file list and writes a deterministic
// tar.gz bundle to out. It returns the completed manifest and the SHA256 of the
// compressed bundle bytes. The manifest's Sources, DeviceID, CapturedAt, Slot,
// Timezone and FullSnapshot must be set by the caller.
func Pack(manifest Manifest, inputs []FileInput, out io.Writer, limits Limits) (Manifest, string, error) {
	if out == nil {
		return Manifest{}, "", errors.New("output writer is nil")
	}
	limits = limits.WithDefaults()
	if len(inputs) == 0 {
		return Manifest{}, "", errors.New("bundle has no input files")
	}
	if len(inputs) > limits.MaxFiles {
		return Manifest{}, "", fmt.Errorf("bundle has %d files (max %d)", len(inputs), limits.MaxFiles)
	}
	if manifest.SchemaVersion == 0 {
		manifest.SchemaVersion = SchemaVersion
	}
	if manifest.BundleIndex == 0 && manifest.BundleCount == 0 {
		manifest.BundleIndex = 1
		manifest.BundleCount = 1
	}
	if manifest.SchemaVersion != SchemaVersion {
		return Manifest{}, "", fmt.Errorf("unsupported manifest schema_version %d (want %d)", manifest.SchemaVersion, SchemaVersion)
	}
	sourceAgents := map[string]string{}
	for _, src := range manifest.Sources {
		sourceAgents[src.ID] = src.Agent
	}

	files := make([]FileEntry, 0, len(inputs))
	seenPath := map[string]bool{}
	var total int64
	for i, in := range inputs {
		if err := validateSourceID(in.SourceID); err != nil {
			return Manifest{}, "", fmt.Errorf("input[%d]: %w", i, err)
		}
		if err := validateAgent(in.Agent); err != nil {
			return Manifest{}, "", fmt.Errorf("input[%d]: %w", i, err)
		}
		agent, ok := sourceAgents[in.SourceID]
		if !ok {
			return Manifest{}, "", fmt.Errorf("input[%d]: source_id %q is not declared in manifest.sources", i, in.SourceID)
		}
		if agent != in.Agent {
			return Manifest{}, "", fmt.Errorf("input[%d]: agent %q does not match source %q agent %q", i, in.Agent, in.SourceID, agent)
		}
		rel, err := ValidateRelativePath(in.RelativePath)
		if err != nil {
			return Manifest{}, "", fmt.Errorf("input[%d]: %w", i, err)
		}
		entryPath := FilesPrefix + in.SourceID + "/" + rel
		if seenPath[entryPath] {
			return Manifest{}, "", fmt.Errorf("input[%d]: duplicate path %q", i, entryPath)
		}
		seenPath[entryPath] = true
		size, sum, mtime, err := hashFile(in.Path, limits.MaxFileBytes)
		if err != nil {
			return Manifest{}, "", fmt.Errorf("input[%d]: %w", i, err)
		}
		if size > limits.MaxUnpackedBytes-total {
			return Manifest{}, "", fmt.Errorf("bundle total size exceeds limit %d", limits.MaxUnpackedBytes)
		}
		total += size
		files = append(files, FileEntry{
			Path:         entryPath,
			SourceID:     in.SourceID,
			Agent:        in.Agent,
			RelativePath: rel,
			Size:         size,
			SHA256:       sum,
			Mtime:        mtime.UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	manifest.Files = files
	if err := ValidateManifest(&manifest, limits); err != nil {
		return Manifest{}, "", err
	}

	// Build a path -> input lookup for streaming the tar entries.
	byPath := make(map[string]string, len(inputs))
	for _, in := range inputs {
		rel, _ := ValidateRelativePath(in.RelativePath)
		byPath[FilesPrefix+in.SourceID+"/"+rel] = in.Path
	}

	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return Manifest{}, "", err
	}
	manifestJSON = append(manifestJSON, '\n')

	bundleHash := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(out, bundleHash), limit: limits.MaxBundleBytes}
	gz := gzip.NewWriter(cw)
	tw := tar.NewWriter(gz)
	writeErr := func() error {
		if err := writeTarBytes(tw, ManifestName, manifestJSON); err != nil {
			return err
		}
		for _, entry := range manifest.Files {
			srcPath := byPath[entry.Path]
			if err := writeTarFile(tw, entry, srcPath); err != nil {
				return err
			}
		}
		return nil
	}()
	if writeErr != nil {
		_ = tw.Close()
		_ = gz.Close()
		if cw.exceeded || errors.Is(writeErr, ErrBundleTooLarge) {
			return Manifest{}, "", fmt.Errorf("%w: exceeds max %d", ErrBundleTooLarge, limits.MaxBundleBytes)
		}
		return Manifest{}, "", writeErr
	}
	if err := tw.Close(); err != nil {
		_ = gz.Close()
		return Manifest{}, "", err
	}
	if err := gz.Close(); err != nil {
		return Manifest{}, "", err
	}
	if cw.exceeded || cw.n > limits.MaxBundleBytes {
		return Manifest{}, "", fmt.Errorf("%w: compressed size %d exceeds max %d", ErrBundleTooLarge, cw.n, limits.MaxBundleBytes)
	}
	return manifest, hex.EncodeToString(bundleHash.Sum(nil)), nil
}

type countingWriter struct {
	w        io.Writer
	n        int64
	limit    int64
	exceeded bool
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if c.limit > 0 && c.n+int64(len(p)) > c.limit {
		c.exceeded = true
		return 0, ErrBundleTooLarge
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func writeTarBytes(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     int64(len(data)),
		Typeflag: tar.TypeReg,
		ModTime:  time.Unix(0, 0).UTC(),
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func writeTarFile(tw *tar.Writer, entry FileEntry, srcPath string) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open %q: %w", srcPath, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %q: %w", srcPath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("input %q is not a regular file", srcPath)
	}
	hdr := &tar.Header{
		Name:     entry.Path,
		Mode:     0o644,
		Size:     entry.Size,
		Typeflag: tar.TypeReg,
		ModTime:  time.Unix(0, 0).UTC(),
		Format:   tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.CopyN(io.MultiWriter(tw, h), f, entry.Size)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return fmt.Errorf("input %q shrank after hashing", srcPath)
		}
		return err
	}
	if n != entry.Size {
		return fmt.Errorf("input %q size changed after hashing", srcPath)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != entry.SHA256 {
		return fmt.Errorf("input %q changed after hashing", srcPath)
	}
	return nil
}
