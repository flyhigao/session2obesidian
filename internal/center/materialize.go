package center

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/ingest"
	"github.com/flyhigao/session2obesidian/internal/store"
)

// Materialized describes the raw view rebuilt for one device.
type Materialized struct {
	DeviceID     string
	WorkRoot     string
	ExtraSources []config.ExtraSource
	Files        int
	Sources      int
}

// MaterializeDevice rebuilds work_dir/<device_id> from the latest raw_files
// records and the content-addressed raw_blobs archive. Every blob is validated
// and hashed while copying; the final view is swapped into place atomically.
func MaterializeDevice(ctx context.Context, cfg *ingest.Config, st *store.Store, deviceID string) (*Materialized, error) {
	if cfg == nil {
		return nil, errors.New("ingest config is nil")
	}
	if st == nil {
		return nil, errors.New("store is nil")
	}
	if err := bundle.ValidateDeviceID(deviceID); err != nil {
		return nil, fmt.Errorf("device id: %w", err)
	}
	files, err := st.ListRawFiles(deviceID)
	if err != nil {
		return nil, fmt.Errorf("list raw files: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no raw files archived for device %s", deviceID)
	}
	blobs, err := st.ListRawBlobs()
	if err != nil {
		return nil, fmt.Errorf("list raw blobs: %w", err)
	}
	blobBySHA := make(map[string]store.RawBlob, len(blobs))
	for _, b := range blobs {
		blobBySHA[b.SHA256] = b
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o750); err != nil {
		return nil, fmt.Errorf("create work dir: %w", err)
	}
	tmpDir, err := os.MkdirTemp(cfg.WorkDir, ".materialize-"+deviceID+"-")
	if err != nil {
		return nil, fmt.Errorf("create materialize temp dir: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	agentBySource := map[string]string{}
	sourceIDs := map[string]bool{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := bundle.ValidateSourceID(f.SourceID); err != nil {
			return nil, fmt.Errorf("raw file source_id %q: %w", f.SourceID, err)
		}
		if err := bundle.ValidateAgent(f.Agent); err != nil {
			return nil, fmt.Errorf("raw file agent %q: %w", f.Agent, err)
		}
		cleanRel, err := bundle.ValidateRelativePath(filepath.ToSlash(f.RelativePath))
		if err != nil {
			return nil, fmt.Errorf("raw file %s/%s: %w", f.SourceID, f.RelativePath, err)
		}
		if prev, ok := agentBySource[f.SourceID]; ok && prev != f.Agent {
			return nil, fmt.Errorf("raw source %s has conflicting agents %q and %q", f.SourceID, prev, f.Agent)
		}
		agentBySource[f.SourceID] = f.Agent
		sourceIDs[f.SourceID] = true

		blob, ok := blobBySHA[f.SHA256]
		if !ok {
			return nil, fmt.Errorf("raw blob %s missing from archive index", f.SHA256)
		}
		if blob.Size != f.Size && blob.Size > 0 {
			return nil, fmt.Errorf("raw blob %s size %d does not match file size %d", f.SHA256, blob.Size, f.Size)
		}
		blobPath, err := resolveArchivePath(cfg.ArchiveDir, blob.Path)
		if err != nil {
			return nil, fmt.Errorf("blob %s path: %w", f.SHA256, err)
		}
		dest := filepath.Join(tmpDir, f.SourceID, filepath.FromSlash(materializedRelativePath(f.Agent, cleanRel)))
		if err := copyBlobValidated(ctx, blobPath, dest, f.Size, f.SHA256); err != nil {
			return nil, fmt.Errorf("materialize %s/%s: %w", f.SourceID, cleanRel, err)
		}
	}

	finalDir := filepath.Join(cfg.WorkDir, deviceID)
	if err := swapDir(tmpDir, finalDir); err != nil {
		return nil, fmt.Errorf("install materialized view: %w", err)
	}
	cleanup = false

	ids := make([]string, 0, len(sourceIDs))
	for id := range sourceIDs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	extra := make([]config.ExtraSource, 0, len(ids))
	for _, id := range ids {
		extra = append(extra, config.ExtraSource{Agent: agentBySource[id], Root: filepath.Join(finalDir, id)})
	}
	return &Materialized{
		DeviceID:     deviceID,
		WorkRoot:     finalDir,
		ExtraSources: extra,
		Files:        len(files),
		Sources:      len(ids),
	}, nil
}

// materializedRelativePath keeps DSH session files under sessions/ in the
// materialized view. Agent source roots may be either a DSH home directory
// (relative paths already start with sessions/) or the sessions directory
// itself (relative paths start with the project slug).
func materializedRelativePath(agent, cleanRel string) string {
	if agent == "dsh" && cleanRel != "sessions" && !strings.HasPrefix(cleanRel, "sessions/") {
		return "sessions/" + cleanRel
	}
	return cleanRel
}

func resolveArchivePath(archiveDir, rel string) (string, error) {
	rel = strings.TrimSpace(filepath.ToSlash(rel))
	if rel == "" || strings.HasPrefix(rel, "/") || filepath.IsAbs(rel) {
		return "", fmt.Errorf("invalid relative blob path %q", rel)
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", fmt.Errorf("blob path %q escapes archive dir", rel)
		}
	}
	clean := filepath.Clean(filepath.Join(archiveDir, filepath.FromSlash(rel)))
	if !strings.HasPrefix(clean, filepath.Clean(archiveDir)+string(filepath.Separator)) {
		return "", fmt.Errorf("blob path %q escapes archive dir", rel)
	}
	return clean, nil
}

func copyBlobValidated(ctx context.Context, src, dest string, expectedSize int64, expectedSHA string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("archived blob %q is not a regular file", src)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
		return err
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("duplicate raw path in materialized view: %s", dest)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(dest)
		}
	}()
	h := sha256.New()
	w := io.MultiWriter(out, h)
	buf := make([]byte, 64*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if written != expectedSize {
		return fmt.Errorf("blob size %d does not match expected %d", written, expectedSize)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != expectedSHA {
		return fmt.Errorf("blob sha256 %s does not match expected %s", got, expectedSHA)
	}
	ok = true
	return nil
}

func swapDir(tmpDir, finalDir string) error {
	if _, err := os.Lstat(finalDir); errors.Is(err, os.ErrNotExist) {
		return os.Rename(tmpDir, finalDir)
	} else if err != nil {
		return err
	}
	backup := finalDir + ".old"
	_ = os.RemoveAll(backup)
	if err := os.Rename(finalDir, backup); err != nil {
		return err
	}
	if err := os.Rename(tmpDir, finalDir); err != nil {
		_ = os.Rename(backup, finalDir)
		return err
	}
	return os.RemoveAll(backup)
}
