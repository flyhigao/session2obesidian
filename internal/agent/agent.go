package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/bundle"
	"github.com/flyhigao/session2obesidian/internal/hostinfo"
	"github.com/flyhigao/session2obesidian/internal/platform"
)

// RunOptions controls one agent run.
type RunOptions struct {
	DryRun bool
	Full   bool
	Force  bool
	Now    time.Time
}

// BundleSummary describes one uploaded bundle in a run summary.
type BundleSummary struct {
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Index     int    `json:"bundle_index"`
	Count     int    `json:"bundle_count"`
	Files     int    `json:"files"`
}

// RunSummary is the machine-readable result of one agent run.
type RunSummary struct {
	Status          string          `json:"status"`
	DryRun          bool            `json:"dry_run,omitempty"`
	Slot            string          `json:"slot"`
	CapturedAt      string          `json:"captured_at"`
	RunID           string          `json:"run_id,omitempty"`
	Mode            string          `json:"mode"` // full, incremental, none
	FullSnapshot    bool            `json:"full_snapshot"`
	ScannedFiles    int             `json:"scanned_files"`
	ChangedFiles    int             `json:"changed_files"`
	UploadedFiles   int             `json:"uploaded_files"`
	UploadedBundles []BundleSummary `json:"uploaded_bundles,omitempty"`
	PendingBundles  int             `json:"pending_bundles"`
	Warnings        []string        `json:"warnings,omitempty"`
	SkippedReason   string          `json:"skipped_reason,omitempty"`
}

// Agent ties configuration, state, scanning, packing and uploading together.
type Agent struct {
	Config   *Config
	Uploader *Uploader
	Now      func() time.Time
}

// New creates an Agent with the resolved token and default uploader. Callers
// may replace Uploader.Client or Uploader.RetryDelay in tests.
func New(cfg *Config, token string) *Agent {
	return &Agent{
		Config:   cfg,
		Uploader: NewUploader(cfg, token, nil),
		Now:      time.Now,
	}
}

// Run performs one schedule check, incremental scan, pack and upload. State
// cursors advance only after the server-side MOVE succeeds. Pending cached
// bundles from a previous failure are retried before new scanning.
func (a *Agent) Run(ctx context.Context, opts RunOptions) (RunSummary, error) {
	if a == nil || a.Config == nil {
		return RunSummary{}, errors.New("agent is not configured")
	}
	cfg := a.Config
	if cfg.Location == nil {
		return RunSummary{}, errors.New("config timezone location is not initialized")
	}
	now := opts.Now
	if now.IsZero() {
		if a.Now != nil {
			now = a.Now()
		} else {
			now = time.Now()
		}
	}
	now = now.In(cfg.Location)
	slot, _, err := LatestDueSlotWithInterval(now, cfg.Location, cfg.UploadInterval())
	if err != nil {
		return RunSummary{}, err
	}
	summary := RunSummary{
		Slot:       slot,
		CapturedAt: now.Format(time.RFC3339),
		Mode:       "none",
		DryRun:     opts.DryRun,
	}

	if opts.DryRun {
		st, warn, err := LoadState(cfg.StateFile, cfg.DeviceID)
		if err != nil {
			return summary, err
		}
		summary.Warnings = appendWarning(summary.Warnings, warn)
		summary.PendingBundles = len(st.Pending)
		scanRes, err := ScanSources(cfg.Sources, bundle.DefaultLimits().MaxFileBytes)
		if err != nil {
			return summary, err
		}
		summary.ScannedFiles = len(scanRes.Files)
		summary.Warnings = append(summary.Warnings, scanRes.Stats.Warnings...)
		changed := changedFiles(scanRes.Files, st)
		summary.ChangedFiles = len(changed)
		full := opts.Full || !st.FullSnapshotDone
		summary.FullSnapshot = full
		if full {
			summary.Mode = "full"
		} else if len(changed) > 0 {
			summary.Mode = "incremental"
		}
		summary.Status = "dry_run"
		if len(st.Pending) == 0 {
			summary.RunID = newRunID(slot, now)
		} else {
			summary.RunID = st.Pending[0].RunID
		}
		return summary, nil
	}

	if a.Uploader == nil || a.Uploader.Token == "" {
		return summary, errors.New("WebDAV token is not resolved")
	}
	lock, err := platform.AcquireFileLock(cfg.StateFile + ".lock")
	if err != nil {
		return summary, err
	}
	defer lock.Release()

	st, warn, err := LoadState(cfg.StateFile, cfg.DeviceID)
	if err != nil {
		return summary, err
	}
	summary.Warnings = appendWarning(summary.Warnings, warn)
	summary.PendingBundles = len(st.Pending)

	if len(st.Pending) > 0 {
		flushed, err := a.flushPending(ctx, st, now, &summary)
		if err != nil {
			return summary, err
		}
		if flushed {
			summary.PendingBundles = len(st.Pending)
		}
	}

	due := !opts.Force && !opts.Full && st.LastCheckedSlot == slot
	if due {
		if len(summary.UploadedBundles) > 0 {
			summary.Status = "uploaded"
			summary.PendingBundles = len(st.Pending)
			return summary, nil
		}
		summary.Status = "skipped"
		summary.SkippedReason = "slot already checked"
		summary.PendingBundles = len(st.Pending)
		return summary, nil
	}

	scanRes, err := ScanSources(cfg.Sources, bundle.DefaultLimits().MaxFileBytes)
	if err != nil {
		return summary, err
	}
	summary.ScannedFiles = len(scanRes.Files)
	summary.Warnings = append(summary.Warnings, scanRes.Stats.Warnings...)
	changed := changedFiles(scanRes.Files, st)
	summary.ChangedFiles = len(changed)
	full := opts.Full || !st.FullSnapshotDone
	summary.FullSnapshot = full
	runID := newRunID(slot, now)
	summary.RunID = runID

	filesToPack := changed
	if full {
		summary.Mode = "full"
		filesToPack = scanRes.Files
	} else if len(changed) > 0 {
		summary.Mode = "incremental"
	}

	if len(filesToPack) == 0 {
		st.LastCheckedSlot = slot
		st.LastCheckedAt = now.UTC().Format(time.RFC3339)
		st.LastSlot = slot
		st.LastRunID = runID
		if full {
			st.FullSnapshotDone = true
			st.LastFullAt = now.UTC().Format(time.RFC3339)
			st.LastMode = "full"
		}
		if err := SaveState(cfg.StateFile, st); err != nil {
			return summary, err
		}
		summary.Status = "skipped"
		summary.SkippedReason = "no files to upload"
		summary.PendingBundles = len(st.Pending)
		return summary, nil
	}

	pending, err := a.buildBundles(filesToPack, slot, summary.CapturedAt, full, runID)
	if err != nil {
		return summary, err
	}
	st.Pending = append(st.Pending, pending...)
	if err := SaveState(cfg.StateFile, st); err != nil {
		for _, p := range pending {
			_ = os.Remove(p.BundlePath)
		}
		return summary, err
	}
	summary.PendingBundles = len(st.Pending)
	summary.Status = "pending"

	if _, err := a.flushPending(ctx, st, now, &summary); err != nil {
		summary.PendingBundles = len(st.Pending)
		return summary, err
	}
	summary.PendingBundles = len(st.Pending)
	if len(summary.UploadedBundles) > 0 {
		summary.Status = "uploaded"
	} else {
		summary.Status = "skipped"
		summary.SkippedReason = "no files to upload"
	}
	return summary, nil
}

// flushPending uploads pending bundles in order. It commits cursors and
// removes pending entries only after each MOVE succeeds.
func (a *Agent) flushPending(ctx context.Context, st *State, now time.Time, summary *RunSummary) (bool, error) {
	cfg := a.Config
	uploadedAny := false
	uploadedAt := now.UTC().Format(time.RFC3339)
	for len(st.Pending) > 0 {
		p := st.Pending[0]
		if _, err := os.Lstat(p.BundlePath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				st.removePending(p.BundleName)
				summary.Warnings = append(summary.Warnings, fmt.Sprintf("pending bundle %s is missing from cache; it will be rebuilt on the next scan", p.BundleName))
				// The slot may have been marked checked by an earlier bundle in
				// the same multi-bundle run. Clear it so the missing data is
				// rescanned instead of silently skipping the slot.
				st.LastCheckedSlot = ""
				if err := SaveState(cfg.StateFile, st); err != nil {
					return uploadedAny, err
				}
				continue
			}
			return uploadedAny, fmt.Errorf("stat pending bundle %s: %w", p.BundleName, err)
		}
		if err := a.Uploader.Upload(ctx, p.BundlePath, p.BundleName); err != nil {
			return uploadedAny, err
		}
		mode := "incremental"
		if p.FullSnapshot {
			mode = "full"
		}
		for _, fi := range p.Files {
			st.setCursor(fi, p, now, mode)
		}
		st.removePending(p.BundleName)
		st.LastMode = mode
		st.LastSlot = p.Slot
		st.LastCheckedSlot = p.Slot
		st.LastCheckedAt = uploadedAt
		st.LastUploadAt = uploadedAt
		st.LastRunID = p.RunID
		if p.FullSnapshot && p.BundleIndex == p.BundleCount {
			st.FullSnapshotDone = true
			st.LastFullAt = uploadedAt
		}
		if err := SaveState(cfg.StateFile, st); err != nil {
			return uploadedAny, err
		}
		if err := os.Remove(p.BundlePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("could not remove cached bundle %s: %v", p.BundleName, err))
		}
		summary.UploadedBundles = append(summary.UploadedBundles, BundleSummary{
			Name:      p.BundleName,
			SHA256:    p.BundleSHA256,
			SizeBytes: p.SizeBytes,
			Index:     p.BundleIndex,
			Count:     p.BundleCount,
			Files:     len(p.Files),
		})
		summary.UploadedFiles += len(p.Files)
		uploadedAny = true
	}
	return uploadedAny, nil
}

// buildBundles partitions files into one or more bundles each at most
// cfg.MaxBundleBytes compressed, packs them into cacheDir and returns their
// pending metadata.
func (a *Agent) buildBundles(files []ScannedFile, slot, capturedAt string, full bool, runID string) ([]PendingBundle, error) {
	cfg := a.Config
	if err := os.MkdirAll(cfg.CacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("create cache directory: %w", err)
	}
	limits := bundle.DefaultLimits()
	limits.MaxBundleBytes = cfg.MaxBundleBytes
	host := hostinfo.Detect()
	hostname := host.Hostname
	if hostname == "" {
		hostname, _ = os.Hostname()
	}
	deviceName := strings.TrimSpace(cfg.DeviceName)
	if deviceName == "" {
		deviceName = host.DisplayName()
	}

	makeManifest := func(batch []ScannedFile, index, count int) bundle.Manifest {
		used := map[string]bool{}
		for _, f := range batch {
			used[f.SourceID] = true
		}
		sources := make([]bundle.Source, 0, len(used))
		for _, s := range cfg.Sources {
			if used[s.ID] {
				sources = append(sources, bundle.Source{ID: s.ID, Agent: s.Agent, RootHint: s.RootHint})
			}
		}
		return bundle.Manifest{
			SchemaVersion: bundle.SchemaVersion,
			DeviceID:      cfg.DeviceID,
			DeviceName:    deviceName,
			Hostname:      hostname,
			IPAddress:     host.IPAddress,
			IPStatic:      host.IPStatic,
			CapturedAt:    capturedAt,
			Slot:          slot,
			Timezone:      cfg.Timezone,
			FullSnapshot:  full,
			RunID:         runID,
			BundleIndex:   index,
			BundleCount:   count,
			Sources:       sources,
		}
	}
	inputsFor := func(batch []ScannedFile) []bundle.FileInput {
		out := make([]bundle.FileInput, 0, len(batch))
		for _, f := range batch {
			out = append(out, bundle.FileInput{
				SourceID:     f.SourceID,
				Agent:        f.Agent,
				RelativePath: f.RelativePath,
				Path:         f.Path,
			})
		}
		return out
	}

	// Probe packing to find batches that fit the compressed size limit. A
	// too-large batch is split in half recursively; a single oversized file
	// cannot be represented in the v1 whole-file protocol and is reported.
	batches := make([][]ScannedFile, 0, 1)
	var partition func(batch []ScannedFile) error
	partition = func(batch []ScannedFile) error {
		if len(batch) == 0 {
			return nil
		}
		tmp, err := os.CreateTemp(cfg.CacheDir, ".partition-*.tmp")
		if err != nil {
			return fmt.Errorf("create probe bundle: %w", err)
		}
		tmpName := tmp.Name()
		_, _, packErr := bundle.Pack(makeManifest(batch, 1, 1), inputsFor(batch), tmp, limits)
		closeErr := tmp.Close()
		_ = os.Remove(tmpName)
		if packErr == nil && closeErr == nil {
			batches = append(batches, batch)
			return nil
		}
		if closeErr != nil && packErr == nil {
			return fmt.Errorf("close probe bundle: %w", closeErr)
		}
		if errors.Is(packErr, bundle.ErrBundleTooLarge) {
			if len(batch) == 1 {
				f := batch[0]
				return fmt.Errorf("file %s/%s alone exceeds max bundle size %d bytes", f.SourceID, f.RelativePath, cfg.MaxBundleBytes)
			}
			mid := len(batch) / 2
			if err := partition(batch[:mid]); err != nil {
				return err
			}
			return partition(batch[mid:])
		}
		return packErr
	}
	if err := partition(files); err != nil {
		return nil, err
	}
	if len(batches) == 0 {
		return nil, errors.New("no batches produced")
	}

	pending := make([]PendingBundle, 0, len(batches))
	cleanup := func() {
		for _, p := range pending {
			_ = os.Remove(p.BundlePath)
		}
	}
	for i, batch := range batches {
		index := i + 1
		count := len(batches)
		manifest := makeManifest(batch, index, count)
		tmp, err := os.CreateTemp(cfg.CacheDir, ".bundle-*.tmp")
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("create bundle file: %w", err)
		}
		tmpName := tmp.Name()
		packed, sum, packErr := bundle.Pack(manifest, inputsFor(batch), tmp, limits)
		closeErr := tmp.Close()
		if packErr != nil || closeErr != nil {
			_ = os.Remove(tmpName)
			cleanup()
			if packErr != nil {
				return nil, packErr
			}
			return nil, fmt.Errorf("close bundle file: %w", closeErr)
		}
		name, err := bundle.BundleName(slot, index, sum)
		if err != nil {
			_ = os.Remove(tmpName)
			cleanup()
			return nil, err
		}
		finalPath := filepath.Join(cfg.CacheDir, name)
		if err := os.Remove(finalPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = os.Remove(tmpName)
			cleanup()
			return nil, fmt.Errorf("replace cached bundle: %w", err)
		}
		if err := os.Rename(tmpName, finalPath); err != nil {
			_ = os.Remove(tmpName)
			cleanup()
			return nil, fmt.Errorf("move bundle into cache: %w", err)
		}
		_ = os.Chmod(finalPath, 0o600)
		info, err := os.Lstat(finalPath)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("stat cached bundle: %w", err)
		}
		ids := make([]FileIdentity, 0, len(packed.Files))
		for _, fe := range packed.Files {
			ids = append(ids, FileIdentity{
				SourceID:     fe.SourceID,
				RelativePath: fe.RelativePath,
				Size:         fe.Size,
				Mtime:        fe.Mtime,
				SHA256:       fe.SHA256,
			})
		}
		pending = append(pending, PendingBundle{
			RunID:        runID,
			Slot:         slot,
			CapturedAt:   capturedAt,
			FullSnapshot: full,
			BundleIndex:  index,
			BundleCount:  count,
			BundleName:   name,
			BundleSHA256: sum,
			BundlePath:   finalPath,
			SizeBytes:    info.Size(),
			Files:        ids,
		})
	}
	return pending, nil
}

func newRunID(slot string, now time.Time) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return slot + "-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%s-%d", slot, now.UnixNano())
}

func appendWarning(list []string, w string) []string {
	if strings.TrimSpace(w) != "" {
		list = append(list, w)
	}
	return list
}

// NewTestClient is a small helper for tests that need a custom HTTP client.
func NewTestClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second}
}
