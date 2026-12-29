package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// Ingest batch status values.
const (
	IngestStatusArchived    = "archived"
	IngestStatusProcessed   = "processed"
	IngestStatusQuarantined = "quarantined"
)

// Process job status values.
const (
	JobStatusPending   = "pending"
	JobStatusRunning   = "running"
	JobStatusSucceeded = "succeeded"
	JobStatusFailed    = "failed"
)

// IngestBatch records one bundle received from a device.
type IngestBatch struct {
	ID           int64  `json:"id"`
	DeviceID     string `json:"device_id"`
	DeviceName   string `json:"device_name,omitempty"`
	BundleSHA256 string `json:"bundle_sha256"`
	Slot         string `json:"slot,omitempty"`
	CapturedAt   string `json:"captured_at,omitempty"`
	Status       string `json:"status"`
	ArchivePath  string `json:"archive_path,omitempty"`
	ManifestJSON string `json:"-"`
	Error        string `json:"error,omitempty"`
	FileCount    int    `json:"file_count"`
	ReceivedAt   string `json:"received_at"`
	ProcessedAt  string `json:"processed_at"`
	JobKind      string `json:"job_kind,omitempty"`
}

// RawFile is the latest known version of one source file on a device.
type RawFile struct {
	ID            int64  `json:"id"`
	DeviceID      string `json:"device_id"`
	SourceID      string `json:"source_id"`
	Agent         string `json:"agent"`
	RelativePath  string `json:"relative_path"`
	SHA256        string `json:"sha256"`
	Size          int64  `json:"size"`
	LatestBatchID int64  `json:"latest_batch_id"`
	UpdatedAt     string `json:"updated_at"`
}

// RawBlob is one content-addressed raw file stored in the archive.
type RawBlob struct {
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Path      string `json:"path"`
	CreatedAt string `json:"created_at"`
}

// ProcessJob is a durable queue item for central processing.
type ProcessJob struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	DeviceID    string `json:"device_id"`
	BatchID     int64  `json:"batch_id"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	NextRetryAt string `json:"next_retry_at,omitempty"`
	Error       string `json:"error,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// Device records the latest upload identity seen for a device.
type Device struct {
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name,omitempty"`
	LastSeenAt    string `json:"last_seen_at,omitempty"`
	LastSlot      string `json:"last_slot,omitempty"`
	LastBundleSHA string `json:"last_bundle_sha256,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

// IngestArchiveInput is the transaction payload after a bundle has been
// validated, unpacked, archived and its blobs written to disk.
type IngestArchiveInput struct {
	Batch IngestBatch
	Files []RawFile
	Blobs []RawBlob
}

// RecordIngestArchive atomically records a successful archive. It returns
// duplicate=true when this (device_id, bundle_sha256) was already archived or
// processed; in that case no raw files/jobs are changed. The returned batch ID
// is the existing ID for duplicates.
func (s *Store) RecordIngestArchive(in IngestArchiveInput) (batchID int64, duplicate bool, err error) {
	if s == nil || s.db == nil {
		return 0, false, errors.New("store is nil")
	}
	b := in.Batch
	if b.DeviceID == "" || b.BundleSHA256 == "" {
		return 0, false, errors.New("ingest batch requires device_id and bundle_sha256")
	}
	if b.Status == "" {
		b.Status = IngestStatusArchived
	}
	now := nowRFC3339()
	if b.ReceivedAt == "" {
		b.ReceivedAt = now
	}
	if b.ProcessedAt == "" {
		b.ProcessedAt = now
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()

	var existingID int64
	var existingStatus string
	err = tx.QueryRow(`SELECT id, status FROM ingest_batches WHERE device_id=? AND bundle_sha256=?`, b.DeviceID, b.BundleSHA256).Scan(&existingID, &existingStatus)
	switch {
	case err == nil:
		if existingStatus == IngestStatusArchived || existingStatus == IngestStatusProcessed {
			if err := tx.Commit(); err != nil {
				return 0, false, err
			}
			return existingID, true, nil
		}
		b.ID = existingID
		if _, err := tx.Exec(`UPDATE ingest_batches SET device_id=?, bundle_sha256=?, slot=?, captured_at=?, status=?, archive_path=?, manifest_json=?, error=?, file_count=?, processed_at=? WHERE id=?`,
			b.DeviceID, b.BundleSHA256, b.Slot, b.CapturedAt, b.Status, b.ArchivePath, b.ManifestJSON, b.Error, len(in.Files), b.ProcessedAt, existingID); err != nil {
			return 0, false, fmt.Errorf("update ingest batch: %w", err)
		}
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.Exec(`INSERT INTO ingest_batches(device_id, bundle_sha256, slot, captured_at, status, archive_path, manifest_json, error, file_count, received_at, processed_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			b.DeviceID, b.BundleSHA256, b.Slot, b.CapturedAt, b.Status, b.ArchivePath, b.ManifestJSON, b.Error, len(in.Files), b.ReceivedAt, b.ProcessedAt)
		if err != nil {
			return 0, false, fmt.Errorf("insert ingest batch: %w", err)
		}
		b.ID, err = res.LastInsertId()
		if err != nil {
			return 0, false, err
		}
	default:
		return 0, false, fmt.Errorf("query ingest batch: %w", err)
	}

	for _, blob := range in.Blobs {
		if blob.SHA256 == "" || blob.Path == "" {
			return 0, false, errors.New("raw blob requires sha256 and path")
		}
		created := blob.CreatedAt
		if created == "" {
			created = now
		}
		if _, err := tx.Exec(`INSERT INTO raw_blobs(sha256, size, path, created_at) VALUES(?,?,?,?)
			ON CONFLICT(sha256) DO UPDATE SET size=excluded.size, path=excluded.path`,
			blob.SHA256, blob.Size, blob.Path, created); err != nil {
			return 0, false, fmt.Errorf("upsert raw blob %s: %w", blob.SHA256, err)
		}
	}

	for _, f := range in.Files {
		if f.SourceID == "" || f.RelativePath == "" || f.SHA256 == "" {
			return 0, false, errors.New("raw file requires source_id, relative_path and sha256")
		}
		updated := f.UpdatedAt
		if updated == "" {
			updated = now
		}
		if _, err := tx.Exec(`INSERT INTO raw_files(device_id, source_id, agent, relative_path, sha256, size, latest_batch_id, updated_at)
			VALUES(?,?,?,?,?,?,?,?)
			ON CONFLICT(device_id, source_id, relative_path) DO UPDATE SET
				agent=excluded.agent,
				sha256=excluded.sha256,
				size=excluded.size,
				latest_batch_id=excluded.latest_batch_id,
				updated_at=excluded.updated_at`,
			b.DeviceID, f.SourceID, f.Agent, f.RelativePath, f.SHA256, f.Size, b.ID, updated); err != nil {
			return 0, false, fmt.Errorf("upsert raw file %s/%s: %w", f.SourceID, f.RelativePath, err)
		}
	}

	jobKind := b.JobKind
	if jobKind == "" {
		jobKind = "process"
	}
	if _, err := tx.Exec(`INSERT INTO process_jobs(kind, device_id, batch_id, status, attempts, next_retry_at, error, created_at, updated_at)
		VALUES(?,?,?,?,0,'','',?,?)
		ON CONFLICT(kind, batch_id) DO NOTHING`,
		jobKind, b.DeviceID, b.ID, JobStatusPending, now, now); err != nil {
		return 0, false, fmt.Errorf("insert process job: %w", err)
	}

	if err := upsertDeviceTx(tx, Device{
		DeviceID:      b.DeviceID,
		DeviceName:    b.DeviceName,
		LastSeenAt:    b.ReceivedAt,
		LastSlot:      b.Slot,
		LastBundleSHA: b.BundleSHA256,
		UpdatedAt:     now,
	}); err != nil {
		return 0, false, err
	}

	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return b.ID, false, nil
}

// RecordIngestFailure records a quarantined bundle for audit. It never writes
// raw_files or process_jobs.
func (s *Store) RecordIngestFailure(b IngestBatch) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("store is nil")
	}
	if b.DeviceID == "" || b.BundleSHA256 == "" {
		return 0, errors.New("ingest failure requires device_id and bundle_sha256")
	}
	now := nowRFC3339()
	if b.Status == "" {
		b.Status = IngestStatusQuarantined
	}
	if b.ReceivedAt == "" {
		b.ReceivedAt = now
	}
	if b.ProcessedAt == "" {
		b.ProcessedAt = now
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRow(`SELECT id FROM ingest_batches WHERE device_id=? AND bundle_sha256=?`, b.DeviceID, b.BundleSHA256).Scan(&id)
	switch {
	case err == nil:
		if _, err := tx.Exec(`UPDATE ingest_batches SET slot=?, captured_at=?, status=?, archive_path=?, manifest_json=?, error=?, file_count=0, processed_at=? WHERE id=?`,
			b.Slot, b.CapturedAt, b.Status, b.ArchivePath, b.ManifestJSON, b.Error, b.ProcessedAt, id); err != nil {
			return 0, fmt.Errorf("update failed ingest batch: %w", err)
		}
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.Exec(`INSERT INTO ingest_batches(device_id, bundle_sha256, slot, captured_at, status, archive_path, manifest_json, error, file_count, received_at, processed_at)
			VALUES(?,?,?,?,?,?,?,?,0,?,?)`,
			b.DeviceID, b.BundleSHA256, b.Slot, b.CapturedAt, b.Status, b.ArchivePath, b.ManifestJSON, b.Error, b.ReceivedAt, b.ProcessedAt)
		if err != nil {
			return 0, fmt.Errorf("insert failed ingest batch: %w", err)
		}
		id, err = res.LastInsertId()
		if err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("query failed ingest batch: %w", err)
	}
	if err := upsertDeviceTx(tx, Device{
		DeviceID:   b.DeviceID,
		DeviceName: b.DeviceName,
		LastSeenAt: b.ReceivedAt,
		LastSlot:   b.Slot,
		UpdatedAt:  now,
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func upsertDeviceTx(tx *sql.Tx, d Device) error {
	if d.DeviceID == "" {
		return errors.New("device_id is required")
	}
	now := d.UpdatedAt
	if now == "" {
		now = nowRFC3339()
	}
	if _, err := tx.Exec(`INSERT INTO devices(device_id, device_name, last_seen_at, last_slot, last_bundle_sha256, updated_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(device_id) DO UPDATE SET
			device_name=CASE WHEN excluded.device_name<>'' THEN excluded.device_name ELSE devices.device_name END,
			last_seen_at=CASE WHEN excluded.last_seen_at<>'' THEN excluded.last_seen_at ELSE devices.last_seen_at END,
			last_slot=CASE WHEN excluded.last_slot<>'' THEN excluded.last_slot ELSE devices.last_slot END,
			last_bundle_sha256=CASE WHEN excluded.last_bundle_sha256<>'' THEN excluded.last_bundle_sha256 ELSE devices.last_bundle_sha256 END,
			updated_at=excluded.updated_at`,
		d.DeviceID, d.DeviceName, d.LastSeenAt, d.LastSlot, d.LastBundleSHA, now); err != nil {
		return fmt.Errorf("upsert device %s: %w", d.DeviceID, err)
	}
	return nil
}

// GetIngestBatch returns one batch by device and bundle hash.
func (s *Store) GetIngestBatch(deviceID, bundleSHA string) (*IngestBatch, error) {
	row := s.db.QueryRow(`SELECT id, device_id, bundle_sha256, slot, captured_at, status, archive_path, manifest_json, error, file_count, received_at, processed_at
		FROM ingest_batches WHERE device_id=? AND bundle_sha256=?`, deviceID, bundleSHA)
	return scanIngestBatch(row)
}

// ListIngestBatches returns all batches ordered by receive time and ID.
func (s *Store) ListIngestBatches() ([]IngestBatch, error) {
	rows, err := s.db.Query(`SELECT id, device_id, bundle_sha256, slot, captured_at, status, archive_path, manifest_json, error, file_count, received_at, processed_at
		FROM ingest_batches ORDER BY received_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IngestBatch
	for rows.Next() {
		b, err := scanIngestBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

func scanIngestBatch(sc interface{ Scan(...any) error }) (*IngestBatch, error) {
	var b IngestBatch
	err := sc.Scan(&b.ID, &b.DeviceID, &b.BundleSHA256, &b.Slot, &b.CapturedAt, &b.Status, &b.ArchivePath, &b.ManifestJSON, &b.Error, &b.FileCount, &b.ReceivedAt, &b.ProcessedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// ListRawFiles returns latest raw file records, optionally filtered by device.
func (s *Store) ListRawFiles(deviceID string) ([]RawFile, error) {
	query := `SELECT id, device_id, source_id, agent, relative_path, sha256, size, latest_batch_id, updated_at FROM raw_files`
	args := []any{}
	if deviceID != "" {
		query += ` WHERE device_id=?`
		args = append(args, deviceID)
	}
	query += ` ORDER BY device_id, source_id, relative_path`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RawFile
	for rows.Next() {
		var f RawFile
		if err := rows.Scan(&f.ID, &f.DeviceID, &f.SourceID, &f.Agent, &f.RelativePath, &f.SHA256, &f.Size, &f.LatestBatchID, &f.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ListRawBlobs returns all content-addressed blobs.
func (s *Store) ListRawBlobs() ([]RawBlob, error) {
	rows, err := s.db.Query(`SELECT sha256, size, path, created_at FROM raw_blobs ORDER BY sha256`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RawBlob
	for rows.Next() {
		var b RawBlob
		if err := rows.Scan(&b.SHA256, &b.Size, &b.Path, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListProcessJobs returns queue jobs, optionally filtered by status.
func (s *Store) ListProcessJobs(status string) ([]ProcessJob, error) {
	query := `SELECT id, kind, device_id, batch_id, status, attempts, next_retry_at, error, created_at, updated_at FROM process_jobs`
	args := []any{}
	if status != "" {
		query += ` WHERE status=?`
		args = append(args, status)
	}
	query += ` ORDER BY id`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProcessJob
	for rows.Next() {
		var j ProcessJob
		if err := rows.Scan(&j.ID, &j.Kind, &j.DeviceID, &j.BatchID, &j.Status, &j.Attempts, &j.NextRetryAt, &j.Error, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// GetDevice returns one device record.
func (s *Store) GetDevice(deviceID string) (*Device, error) {
	var d Device
	err := s.db.QueryRow(`SELECT device_id, device_name, last_seen_at, last_slot, last_bundle_sha256, updated_at FROM devices WHERE device_id=?`, deviceID).
		Scan(&d.DeviceID, &d.DeviceName, &d.LastSeenAt, &d.LastSlot, &d.LastBundleSHA, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// ListDevices returns all known devices ordered by ID.
func (s *Store) ListDevices() ([]Device, error) {
	rows, err := s.db.Query(`SELECT device_id, device_name, last_seen_at, last_slot, last_bundle_sha256, updated_at FROM devices ORDER BY device_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.DeviceID, &d.DeviceName, &d.LastSeenAt, &d.LastSlot, &d.LastBundleSHA, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
