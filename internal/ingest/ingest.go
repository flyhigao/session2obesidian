package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/store"
)

// Options controls one ingestion pass.
type Options struct {
	// DeviceID limits the pass to one device directory. Empty scans all
	// valid device directories under serve_root.
	DeviceID string
}

// Item describes the outcome for one inbox bundle file.
type Item struct {
	DeviceID     string `json:"device_id"`
	File         string `json:"file"`
	BundleSHA256 string `json:"bundle_sha256,omitempty"`
	Status       string `json:"status"` // archived, duplicate, quarantined
	BatchID      int64  `json:"batch_id,omitempty"`
	Files        int    `json:"files,omitempty"`
	Blobs        int    `json:"blobs,omitempty"`
	Error        string `json:"error,omitempty"`
}

// Summary is the machine-readable result of one ingestion pass.
type Summary struct {
	Scanned     int    `json:"scanned"`
	Archived    int    `json:"archived"`
	Duplicates  int    `json:"duplicates"`
	Quarantined int    `json:"quarantined"`
	Files       int    `json:"files"`
	Blobs       int    `json:"blobs"`
	Jobs        int    `json:"jobs"`
	Items       []Item `json:"items"`
}

// Ingester scans inboxes and archives validated bundles.
type Ingester struct {
	cfg *Config
	st  *store.Store
	now func() time.Time
}

// New creates an ingester and prepares its archive/work directories.
func New(cfg *Config, st *store.Store) (*Ingester, error) {
	if cfg == nil {
		return nil, errors.New("ingest config is nil")
	}
	if st == nil {
		return nil, errors.New("store is nil")
	}
	for _, dir := range []string{cfg.ArchiveDir, cfg.QuarantineDir, cfg.WorkDir} {
		if err := ensureDir(dir, 0o750); err != nil {
			return nil, err
		}
	}
	for _, dir := range []string{
		filepath.Join(cfg.ArchiveDir, "bundles"),
		filepath.Join(cfg.ArchiveDir, "blobs"),
		filepath.Join(cfg.WorkDir, "tmp"),
	} {
		if err := ensureDir(dir, 0o750); err != nil {
			return nil, err
		}
	}
	return &Ingester{cfg: cfg, st: st, now: time.Now}, nil
}

// Run scans all eligible inbox bundles once.
func (in *Ingester) Run(ctx context.Context, opts Options) (Summary, error) {
	var sum Summary
	sum.Items = []Item{}
	if ctx == nil {
		ctx = context.Background()
	}
	deviceFilter := strings.TrimSpace(opts.DeviceID)
	if deviceFilter != "" {
		if err := bundle.ValidateDeviceID(deviceFilter); err != nil {
			return sum, fmt.Errorf("device filter: %w", err)
		}
	}
	entries, err := os.ReadDir(in.cfg.ServeRoot)
	if err != nil {
		return sum, fmt.Errorf("read serve_root: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if deviceFilter != "" && name != deviceFilter {
			continue
		}
		if err := bundle.ValidateDeviceID(name); err != nil {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, deviceID := range names {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		deviceDir := filepath.Join(in.cfg.ServeRoot, deviceID)
		info, err := os.Lstat(deviceDir)
		if err != nil {
			return sum, fmt.Errorf("stat device dir %s: %w", deviceID, err)
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		inbox := filepath.Join(deviceDir, "inbox")
		inInfo, err := os.Lstat(inbox)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return sum, fmt.Errorf("stat inbox for %s: %w", deviceID, err)
		}
		if !inInfo.IsDir() || inInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if _, err := in.scanInbox(ctx, deviceID, inbox, &sum); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

func (in *Ingester) scanInbox(ctx context.Context, deviceID, inbox string, sum *Summary) ([]string, error) {
	entries, err := os.ReadDir(inbox)
	if err != nil {
		return nil, fmt.Errorf("read inbox %s: %w", deviceID, err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".part") || !strings.HasSuffix(name, ".tar.gz") {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		srcPath := filepath.Join(inbox, name)
		info, err := os.Lstat(srcPath)
		if err != nil {
			return nil, fmt.Errorf("stat inbox file %s/%s: %w", deviceID, name, err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		sum.Scanned++
		item, err := in.processBundle(ctx, deviceID, srcPath, name)
		if err != nil {
			return nil, err
		}
		switch item.Status {
		case "archived":
			sum.Archived++
			sum.Files += item.Files
			sum.Blobs += item.Blobs
			sum.Jobs++
		case "duplicate":
			sum.Duplicates++
		case "quarantined":
			sum.Quarantined++
		}
		sum.Items = append(sum.Items, item)
	}
	return names, nil
}

func (in *Ingester) processBundle(ctx context.Context, deviceID, srcPath, filename string) (Item, error) {
	limits := in.cfg.BundleLimits()
	item := Item{DeviceID: deviceID, File: filename}

	size, err := fileSize(srcPath)
	if err != nil {
		return item, err
	}
	sha, err := sha256File(ctx, srcPath)
	if err != nil {
		return item, fmt.Errorf("hash %s/%s: %w", deviceID, filename, err)
	}
	item.BundleSHA256 = sha

	// Fast path: a previously archived bundle is idempotent. Remove only the
	// inbox copy; never touch archive/raw state.
	existing, err := in.st.GetIngestBatch(deviceID, sha)
	if err == nil && existing != nil && (existing.Status == store.IngestStatusArchived || existing.Status == store.IngestStatusProcessed) {
		if err := os.Remove(srcPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return item, fmt.Errorf("remove duplicate inbox bundle %s/%s: %w", deviceID, filename, err)
		}
		item.Status = "duplicate"
		item.BatchID = existing.ID
		item.Files = existing.FileCount
		return item, nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return item, fmt.Errorf("query ingest batch for %s/%s: %w", deviceID, filename, err)
	}

	fail := func(reason error) (Item, error) {
		qrel, qerr := in.quarantineBundle(deviceID, filename, srcPath, sha)
		if qerr != nil {
			return item, fmt.Errorf("quarantine %s/%s after %v: %w", deviceID, filename, reason, qerr)
		}
		batchID, recErr := in.st.RecordIngestFailure(store.IngestBatch{
			DeviceID:     deviceID,
			BundleSHA256: sha,
			Status:       store.IngestStatusQuarantined,
			ArchivePath:  qrel,
			Error:        truncateError(reason.Error()),
			ReceivedAt:   in.now().UTC().Format(time.RFC3339),
			ProcessedAt:  in.now().UTC().Format(time.RFC3339),
		})
		if recErr != nil {
			return item, fmt.Errorf("record quarantine for %s/%s: %w", deviceID, filename, recErr)
		}
		item.Status = "quarantined"
		item.BatchID = batchID
		item.Error = truncateError(reason.Error())
		return item, nil
	}

	if size > limits.MaxBundleBytes {
		return fail(fmt.Errorf("bundle compressed size %d exceeds max_bundle_bytes %d", size, limits.MaxBundleBytes))
	}

	tmpDir, err := os.MkdirTemp(filepath.Join(in.cfg.WorkDir, "tmp"), "ingest-*")
	if err != nil {
		return item, fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	f, err := os.Open(srcPath)
	if err != nil {
		return item, fmt.Errorf("open inbox bundle %s/%s: %w", deviceID, filename, err)
	}
	unp, unpackErr := bundle.UnpackSafe(f, tmpDir, limits)
	closeErr := f.Close()
	if unpackErr != nil {
		return fail(fmt.Errorf("unpack bundle: %w", unpackErr))
	}
	if closeErr != nil {
		return item, fmt.Errorf("close inbox bundle %s/%s: %w", deviceID, filename, closeErr)
	}
	m := unp.Manifest
	if m.DeviceID != deviceID {
		return fail(fmt.Errorf("manifest device_id %q does not match upload directory %q", m.DeviceID, deviceID))
	}
	// Archive the exact compressed bundle first (atomic temp+rename).
	archiveRel, err := in.archiveBundle(ctx, deviceID, sha, srcPath)
	if err != nil {
		return item, fmt.Errorf("archive bundle %s/%s: %w", deviceID, filename, err)
	}

	// Write content-addressed blobs and build raw metadata.
	rawFiles := make([]store.RawFile, 0, len(m.Files))
	blobs := make([]store.RawBlob, 0, len(m.Files))
	seenBlob := map[string]bool{}
	entries := append([]bundle.FileEntry(nil), m.Files...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	now := in.now().UTC().Format(time.RFC3339)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return item, err
		}
		src := filepath.Join(tmpDir, filepath.FromSlash(entry.Path))
		blobRel, err := in.storeBlob(ctx, entry, src)
		if err != nil {
			return item, fmt.Errorf("store blob %s: %w", entry.SHA256, err)
		}
		if !seenBlob[entry.SHA256] {
			seenBlob[entry.SHA256] = true
			blobs = append(blobs, store.RawBlob{
				SHA256:    entry.SHA256,
				Size:      entry.Size,
				Path:      blobRel,
				CreatedAt: now,
			})
		}
		rawFiles = append(rawFiles, store.RawFile{
			DeviceID:     deviceID,
			SourceID:     entry.SourceID,
			Agent:        entry.Agent,
			RelativePath: entry.RelativePath,
			SHA256:       entry.SHA256,
			Size:         entry.Size,
			UpdatedAt:    now,
		})
	}

	manifestJSON, err := json.Marshal(m)
	if err != nil {
		return item, fmt.Errorf("marshal manifest: %w", err)
	}
	recv := in.now().UTC().Format(time.RFC3339)
	displayName := bundle.DisplayDeviceName(&m)
	if displayName == "" {
		displayName = deviceID
	}
	batch := store.IngestBatch{
		DeviceID:     deviceID,
		DeviceName:   displayName,
		BundleSHA256: sha,
		Slot:         m.Slot,
		CapturedAt:   m.CapturedAt,
		Status:       store.IngestStatusArchived,
		ArchivePath:  archiveRel,
		ManifestJSON: string(manifestJSON),
		FileCount:    len(rawFiles),
		ReceivedAt:   recv,
		ProcessedAt:  recv,
	}
	batchID, duplicate, err := in.st.RecordIngestArchive(store.IngestArchiveInput{
		Batch: batch,
		Files: rawFiles,
		Blobs: blobs,
	})
	if err != nil {
		return item, fmt.Errorf("record ingest archive %s/%s: %w", deviceID, filename, err)
	}
	if err := os.Remove(srcPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return item, fmt.Errorf("remove archived inbox bundle %s/%s: %w", deviceID, filename, err)
	}
	item.BatchID = batchID
	item.Files = len(rawFiles)
	item.Blobs = len(blobs)
	if duplicate {
		item.Status = "duplicate"
	} else {
		item.Status = "archived"
	}
	return item, nil
}

func (in *Ingester) archiveBundle(ctx context.Context, deviceID, sha, srcPath string) (string, error) {
	dir := filepath.Join(in.cfg.ArchiveDir, "bundles", deviceID)
	if err := ensureDir(dir, 0o750); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, sha+".tar.gz")
	info, err := os.Lstat(srcPath)
	if err != nil {
		return "", err
	}
	if err := copyAtomic(ctx, srcPath, dest, info.Size(), sha, 0o640); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(in.cfg.ArchiveDir, dest)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func (in *Ingester) storeBlob(ctx context.Context, entry bundle.FileEntry, srcPath string) (string, error) {
	if len(entry.SHA256) < 2 {
		return "", fmt.Errorf("invalid sha256 %q", entry.SHA256)
	}
	dir := filepath.Join(in.cfg.ArchiveDir, "blobs", entry.SHA256[:2])
	if err := ensureDir(dir, 0o750); err != nil {
		return "", err
	}
	dest := filepath.Join(dir, entry.SHA256)
	if err := copyAtomic(ctx, srcPath, dest, entry.Size, entry.SHA256, 0o640); err != nil {
		return "", err
	}
	rel, err := filepath.Rel(in.cfg.ArchiveDir, dest)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func (in *Ingester) quarantineBundle(deviceID, filename, srcPath, sha string) (string, error) {
	dir := filepath.Join(in.cfg.QuarantineDir, deviceID)
	if err := ensureDir(dir, 0o750); err != nil {
		return "", err
	}
	prefix := sha
	if len(prefix) > 16 {
		prefix = prefix[:16]
	}
	name := prefix + "-" + filename
	dest := filepath.Join(dir, name)
	for i := 1; ; i++ {
		if _, err := os.Lstat(dest); errors.Is(err, os.ErrNotExist) {
			break
		}
		dest = filepath.Join(dir, fmt.Sprintf("%s-%d-%s", prefix, i, filename))
	}
	if err := moveFile(srcPath, dest); err != nil {
		return "", err
	}
	_ = os.Chmod(dest, 0o600)
	rel, err := filepath.Rel(in.cfg.QuarantineDir, dest)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func copyAtomic(ctx context.Context, src, dest string, expectedSize int64, expectedSHA string, mode os.FileMode) error {
	if info, err := os.Lstat(dest); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("destination %q is not a regular file", dest)
		}
		if info.Size() == expectedSize {
			got, err := sha256File(ctx, dest)
			if err != nil {
				return err
			}
			if got == expectedSHA {
				return nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		tmp.Close()
		return err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), readerWithContext(ctx, in))
	closeInErr := in.Close()
	if copyErr != nil {
		tmp.Close()
		return copyErr
	}
	if closeInErr != nil {
		tmp.Close()
		return closeInErr
	}
	if n != expectedSize {
		tmp.Close()
		return fmt.Errorf("copied size %d does not match expected %d", n, expectedSize)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != expectedSHA {
		tmp.Close()
		return fmt.Errorf("copied sha256 %s does not match expected %s", got, expectedSHA)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(dest, mode)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func readerWithContext(ctx context.Context, r io.Reader) io.Reader {
	if ctx == nil {
		return r
	}
	return &ctxReader{ctx: ctx, r: r}
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func moveFile(src, dest string) error {
	if err := os.Rename(src, dest); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dest)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(dest)
		return closeErr
	}
	if err := os.Remove(src); err != nil {
		return err
	}
	return nil
}

func ensureDir(path string, mode os.FileMode) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(path, mode); err != nil {
			return fmt.Errorf("create dir %q: %w", path, err)
		}
		return os.Chmod(path, mode)
	case err != nil:
		return fmt.Errorf("stat dir %q: %w", path, err)
	case info.Mode()&os.ModeSymlink != 0 || !info.IsDir():
		return fmt.Errorf("%q must be a directory (not a symlink)", path)
	default:
		return nil
	}
}

func fileSize(path string) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("%q is not a regular file", path)
	}
	return info.Size(), nil
}

func sha256File(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, readerWithContext(ctx, f)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func truncateError(s string) string {
	const max = 4096
	if len(s) <= max {
		return s
	}
	return s[:max]
}
