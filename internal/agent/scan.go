package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/bundle"
)

// ScannedFile is one stable regular file discovered under a configured root.
type ScannedFile struct {
	SourceID     string
	Agent        string
	RelativePath string
	Path         string
	Size         int64
	SHA256       string
	Mtime        string
}

// ScanStats summarizes a scan round.
type ScanStats struct {
	Files              int      `json:"files"`
	SkippedSymlinks    int      `json:"skipped_symlinks"`
	SkippedNonRegular  int      `json:"skipped_non_regular"`
	SkippedUnsupported int      `json:"skipped_unsupported"`
	Unstable           int      `json:"unstable"`
	Warnings           []string `json:"warnings,omitempty"`
}

// ScanResult is the deterministic result of scanning all configured sources.
type ScanResult struct {
	Files []ScannedFile
	Stats ScanStats
}

// ScanSources walks each source root without following symlinks, hashes every
// regular file and rejects files whose metadata/path identity changes while
// reading (they are retried next round).
func ScanSources(sources []SourceConfig, maxFileBytes int64) (ScanResult, error) {
	if maxFileBytes <= 0 {
		maxFileBytes = bundle.DefaultLimits().MaxFileBytes
	}
	result := ScanResult{}
	for _, src := range sources {
		rootInfo, err := os.Lstat(src.Root)
		if err != nil {
			return ScanResult{}, fmt.Errorf("source %s root: %w", src.ID, err)
		}
		if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
			return ScanResult{}, fmt.Errorf("source %s root %q must be a real directory", src.ID, src.Root)
		}
		err = filepath.WalkDir(src.Root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return fmt.Errorf("walk %q: %w", path, walkErr)
			}
			if path == src.Root {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				result.Stats.SkippedSymlinks++
				result.Stats.Warnings = append(result.Stats.Warnings, fmt.Sprintf("skipped symlink %s", displayRel(src.Root, path)))
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				// DirEntry.Type()==0 is how most filesystems report regular
				// files; defer the final regular-file check to Lstat below.
				if d.Type() != 0 {
					result.Stats.SkippedNonRegular++
					result.Stats.Warnings = append(result.Stats.Warnings, fmt.Sprintf("skipped non-regular file %s", displayRel(src.Root, path)))
					return nil
				}
			}
			rel, err := filepath.Rel(src.Root, path)
			if err != nil {
				return fmt.Errorf("relative path for %q: %w", path, err)
			}
			slashRel := filepath.ToSlash(rel)
			cleanRel, err := bundle.ValidateRelativePath(slashRel)
			if err != nil {
				result.Stats.SkippedUnsupported++
				result.Stats.Warnings = append(result.Stats.Warnings, fmt.Sprintf("skipped unsupported path %q: %v", slashRel, err))
				return nil
			}
			info, err := os.Lstat(path)
			if err != nil {
				return fmt.Errorf("lstat %q: %w", path, err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				result.Stats.SkippedSymlinks++
				return nil
			}
			if !info.Mode().IsRegular() {
				result.Stats.SkippedNonRegular++
				return nil
			}
			sf, unstable, err := hashStableFile(path, maxFileBytes)
			if err != nil {
				return fmt.Errorf("read %q: %w", path, err)
			}
			if unstable {
				result.Stats.Unstable++
				result.Stats.Warnings = append(result.Stats.Warnings, fmt.Sprintf("skipped unstable file %s (changed while reading)", cleanRel))
				return nil
			}
			sf.SourceID = src.ID
			sf.Agent = src.Agent
			sf.RelativePath = cleanRel
			result.Files = append(result.Files, sf)
			return nil
		})
		if err != nil {
			return ScanResult{}, err
		}
	}
	sort.Slice(result.Files, func(i, j int) bool {
		if result.Files[i].SourceID != result.Files[j].SourceID {
			return result.Files[i].SourceID < result.Files[j].SourceID
		}
		return result.Files[i].RelativePath < result.Files[j].RelativePath
	})
	result.Stats.Files = len(result.Files)
	return result, nil
}

func displayRel(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(path)
}

// hashStableFile reads and hashes path while verifying that the path still
// refers to the same regular file with the same size and mtime afterwards.
func hashStableFile(path string, maxBytes int64) (ScannedFile, bool, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return ScannedFile{}, false, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return ScannedFile{}, false, fmt.Errorf("not a regular file")
	}
	if before.Size() > maxBytes {
		return ScannedFile{}, false, fmt.Errorf("exceeds max file size %d", maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return ScannedFile{}, false, err
	}
	defer f.Close()
	openStat, err := f.Stat()
	if err != nil {
		return ScannedFile{}, false, err
	}
	if !openStat.Mode().IsRegular() || !os.SameFile(before, openStat) {
		return ScannedFile{}, true, nil
	}
	if openStat.Size() > maxBytes {
		return ScannedFile{}, false, fmt.Errorf("exceeds max file size %d", maxBytes)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxBytes+1))
	if err != nil {
		return ScannedFile{}, false, err
	}
	if n > maxBytes {
		return ScannedFile{}, false, fmt.Errorf("exceeds max file size %d", maxBytes)
	}
	afterOpen, err := f.Stat()
	if err != nil {
		return ScannedFile{}, false, err
	}
	afterPath, err := os.Lstat(path)
	if err != nil {
		return ScannedFile{}, true, nil
	}
	if !os.SameFile(openStat, afterOpen) || !os.SameFile(afterOpen, afterPath) {
		return ScannedFile{}, true, nil
	}
	if afterOpen.Size() != openStat.Size() || !afterOpen.ModTime().Equal(openStat.ModTime()) {
		return ScannedFile{}, true, nil
	}
	if n != openStat.Size() {
		return ScannedFile{}, true, nil
	}
	return ScannedFile{
		Path:   path,
		Size:   n,
		SHA256: hex.EncodeToString(h.Sum(nil)),
		Mtime:  afterOpen.ModTime().UTC().Format(time.RFC3339),
	}, false, nil
}

// changedFiles filters scanned files against the state cursors. A file is
// changed when it is absent from the cursor or its size/sha256 differs. mtime
// alone is not content: touching a file does not trigger an upload.
func changedFiles(files []ScannedFile, st *State) []ScannedFile {
	out := make([]ScannedFile, 0, len(files))
	for _, f := range files {
		cur, ok := st.cursorFor(f.SourceID, f.RelativePath)
		if !ok || cur.Size != f.Size || !strings.EqualFold(cur.SHA256, f.SHA256) {
			out = append(out, f)
		}
	}
	return out
}
