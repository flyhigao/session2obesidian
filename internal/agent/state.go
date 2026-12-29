package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// StateSchemaVersion is the agent local state schema.
const StateSchemaVersion = 1

// FileIdentity identifies one scanned file and its content hash.
type FileIdentity struct {
	SourceID     string `json:"source_id"`
	RelativePath string `json:"relative_path"`
	Size         int64  `json:"size"`
	Mtime        string `json:"mtime"`
	SHA256       string `json:"sha256"`
}

// FileCursor records that a file version was successfully uploaded. It is
// only advanced after the server-side MOVE succeeds.
type FileCursor struct {
	FileIdentity
	UploadedAt string `json:"uploaded_at"`
	Slot       string `json:"slot"`
	RunID      string `json:"run_id"`
	Mode       string `json:"mode"` // full or incremental
}

// PendingBundle is a cached, fully built bundle waiting for upload. Pending
// bundles are persisted before network I/O so a crash/network failure can
// retry the exact same bundle and only advance cursors after MOVE succeeds.
type PendingBundle struct {
	RunID        string         `json:"run_id"`
	Slot         string         `json:"slot"`
	CapturedAt   string         `json:"captured_at"`
	FullSnapshot bool           `json:"full_snapshot"`
	BundleIndex  int            `json:"bundle_index"`
	BundleCount  int            `json:"bundle_count"`
	BundleName   string         `json:"bundle_name"`
	BundleSHA256 string         `json:"bundle_sha256"`
	BundlePath   string         `json:"bundle_path"`
	SizeBytes    int64          `json:"size_bytes"`
	Files        []FileIdentity `json:"files"`
}

// State is the local incremental cursor. It deliberately records both the
// last full snapshot and the last uploaded slot/run/mode so "first full,
// then only changed" is explicit and auditable.
type State struct {
	SchemaVersion    int                              `json:"schema_version"`
	DeviceID         string                           `json:"device_id"`
	FullSnapshotDone bool                             `json:"full_snapshot_done"`
	LastMode         string                           `json:"last_mode,omitempty"`
	LastSlot         string                           `json:"last_slot,omitempty"`
	LastCheckedSlot  string                           `json:"last_checked_slot,omitempty"`
	LastCheckedAt    string                           `json:"last_checked_at,omitempty"`
	LastFullAt       string                           `json:"last_full_at,omitempty"`
	LastUploadAt     string                           `json:"last_upload_at,omitempty"`
	LastRunID        string                           `json:"last_run_id,omitempty"`
	UpdatedAt        string                           `json:"updated_at,omitempty"`
	Files            map[string]map[string]FileCursor `json:"files"`
	Pending          []PendingBundle                  `json:"pending,omitempty"`
}

func newState(deviceID string) *State {
	return &State{
		SchemaVersion: StateSchemaVersion,
		DeviceID:      deviceID,
		Files:         map[string]map[string]FileCursor{},
	}
}

// LoadState loads the local state file. A missing file starts a fresh state
// (meaning the next run is a full snapshot). A corrupt JSON file is moved
// aside and a fresh state is returned with a warning; an unsupported schema or
// device mismatch is an error so newer/other-device state is never clobbered.
func LoadState(path, deviceID string) (*State, string, error) {
	if path == "" {
		return nil, "", errors.New("state path is empty")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return newState(deviceID), "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("stat state: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("state %q is not a regular file", path)
	}
	if info.Size() > 64<<20 {
		return nil, "", fmt.Errorf("state %q exceeds 64 MiB", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", fmt.Errorf("open state: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(f, 64<<20+1))
	closeErr := f.Close()
	if readErr != nil {
		return nil, "", fmt.Errorf("read state: %w", readErr)
	}
	if closeErr != nil {
		return nil, "", fmt.Errorf("close state: %w", closeErr)
	}
	if len(data) > 64<<20 {
		return nil, "", fmt.Errorf("state %q exceeds 64 MiB", path)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		backup := path + ".corrupt-" + time.Now().UTC().Format("20060102T150405Z")
		if renameErr := os.Rename(path, backup); renameErr != nil {
			return nil, "", fmt.Errorf("state is corrupt (%v) and backup failed: %w", err, renameErr)
		}
		return newState(deviceID), fmt.Sprintf("state was corrupt; moved to %s and started a full snapshot", backup), nil
	}
	if st.SchemaVersion != StateSchemaVersion {
		return nil, "", fmt.Errorf("unsupported state schema_version %d (want %d)", st.SchemaVersion, StateSchemaVersion)
	}
	if st.DeviceID == "" {
		st.DeviceID = deviceID
	}
	if st.DeviceID != deviceID {
		return nil, "", fmt.Errorf("state device_id %q does not match config device_id %q", st.DeviceID, deviceID)
	}
	if st.Files == nil {
		st.Files = map[string]map[string]FileCursor{}
	}
	for src := range st.Files {
		if st.Files[src] == nil {
			st.Files[src] = map[string]FileCursor{}
		}
	}
	return &st, "", nil
}

// SaveState atomically writes the state file as JSON with 0600 permissions.
func SaveState(path string, st *State) error {
	if path == "" {
		return errors.New("state path is empty")
	}
	if st == nil {
		return errors.New("state is nil")
	}
	if st.SchemaVersion == 0 {
		st.SchemaVersion = StateSchemaVersion
	}
	if st.Files == nil {
		st.Files = map[string]map[string]FileCursor{}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".s2o-agent-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Windows os.Rename behavior has varied across versions; retry after
		// removing the old file, preserving the temp file on failure.
		if removeErr := os.Remove(path); removeErr == nil {
			if err2 := os.Rename(tmpName, path); err2 == nil {
				return os.Chmod(path, 0o600)
			}
		}
		return fmt.Errorf("replace state: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("chmod state: %w", err)
	}
	return nil
}

func (st *State) setCursor(fi FileIdentity, pending PendingBundle, uploadedAt time.Time, mode string) {
	if st.Files == nil {
		st.Files = map[string]map[string]FileCursor{}
	}
	if st.Files[fi.SourceID] == nil {
		st.Files[fi.SourceID] = map[string]FileCursor{}
	}
	st.Files[fi.SourceID][fi.RelativePath] = FileCursor{
		FileIdentity: fi,
		UploadedAt:   uploadedAt.UTC().Format(time.RFC3339),
		Slot:         pending.Slot,
		RunID:        pending.RunID,
		Mode:         mode,
	}
}

func (st *State) cursorFor(sourceID, rel string) (FileCursor, bool) {
	if st == nil || st.Files == nil {
		return FileCursor{}, false
	}
	m := st.Files[sourceID]
	if m == nil {
		return FileCursor{}, false
	}
	c, ok := m[rel]
	return c, ok
}

func (st *State) removePending(bundleName string) bool {
	for i := range st.Pending {
		if st.Pending[i].BundleName == bundleName {
			st.Pending = append(st.Pending[:i], st.Pending[i+1:]...)
			return true
		}
	}
	return false
}
