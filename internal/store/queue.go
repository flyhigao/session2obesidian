package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// GetIngestBatchByID returns one ingest batch by its numeric ID.
func (s *Store) GetIngestBatchByID(id int64) (*IngestBatch, error) {
	row := s.db.QueryRow(`SELECT id, device_id, bundle_sha256, slot, captured_at, status, archive_path, manifest_json, error, file_count, received_at, processed_at
		FROM ingest_batches WHERE id=?`, id)
	return scanIngestBatch(row)
}

// MarkIngestBatchProcessed marks an archived batch as processed.
func (s *Store) MarkIngestBatchProcessed(id int64, now time.Time) error {
	res, err := s.db.Exec(`UPDATE ingest_batches SET status=?, error='', processed_at=? WHERE id=?`,
		IngestStatusProcessed, formatTime(now), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetIngestBatchError records the latest processing error without changing the
// batch status (retries keep the batch archived).
func (s *Store) SetIngestBatchError(id int64, message string) error {
	_, err := s.db.Exec(`UPDATE ingest_batches SET error=? WHERE id=?`, truncateErr(message), id)
	return err
}

// GetProcessJobByBatch returns the process job for a batch when present.
func (s *Store) GetProcessJobByBatch(batchID int64) (*ProcessJob, error) {
	row := s.db.QueryRow(`SELECT id, kind, device_id, batch_id, status, attempts, next_retry_at, error, created_at, updated_at
		FROM process_jobs WHERE kind='process' AND batch_id=?`, batchID)
	var j ProcessJob
	err := row.Scan(&j.ID, &j.Kind, &j.DeviceID, &j.BatchID, &j.Status, &j.Attempts, &j.NextRetryAt, &j.Error, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// ClaimProcessJob atomically claims the oldest ready pending job of the given
// kind and returns it in running state with Attempts incremented.
func (s *Store) ClaimProcessJob(kind string, now time.Time) (*ProcessJob, bool, error) {
	if s == nil || s.db == nil {
		return nil, false, errors.New("store is nil")
	}
	if strings.TrimSpace(kind) == "" {
		kind = "process"
	}
	nowStr := formatTime(now)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	row := tx.QueryRow(`SELECT id, kind, device_id, batch_id, status, attempts, next_retry_at, error, created_at, updated_at
		FROM process_jobs
		WHERE kind=? AND status=? AND (next_retry_at='' OR next_retry_at<=?)
		ORDER BY id LIMIT 1`, kind, JobStatusPending, nowStr)
	var j ProcessJob
	err = row.Scan(&j.ID, &j.Kind, &j.DeviceID, &j.BatchID, &j.Status, &j.Attempts, &j.NextRetryAt, &j.Error, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return nil, false, err
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	j.Attempts++
	j.Status = JobStatusRunning
	j.NextRetryAt = ""
	j.UpdatedAt = nowStr
	if _, err := tx.Exec(`UPDATE process_jobs SET status=?, attempts=?, next_retry_at='', updated_at=? WHERE id=? AND status=?`,
		JobStatusRunning, j.Attempts, nowStr, j.ID, JobStatusPending); err != nil {
		return nil, false, fmt.Errorf("claim process job: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return &j, true, nil
}

// CompleteProcessJob marks a running job succeeded.
func (s *Store) CompleteProcessJob(id int64, now time.Time) error {
	_, err := s.db.Exec(`UPDATE process_jobs SET status=?, error='', next_retry_at='', updated_at=? WHERE id=?`,
		JobStatusSucceeded, formatTime(now), id)
	return err
}

// FailProcessJob records a job failure. Final failures stay failed; otherwise
// the job returns to pending until nextRetryAt.
func (s *Store) FailProcessJob(id int64, nextRetryAt *time.Time, message string, final bool, now time.Time) error {
	status := JobStatusPending
	next := ""
	if final {
		status = JobStatusFailed
	} else if nextRetryAt != nil {
		next = formatTime(*nextRetryAt)
	}
	_, err := s.db.Exec(`UPDATE process_jobs SET status=?, error=?, next_retry_at=?, updated_at=? WHERE id=?`,
		status, truncateErr(message), next, formatTime(now), id)
	return err
}

// RecoverStaleProcessJobs returns running jobs older than cutoff to pending so
// a crashed worker's work can be retried. The interrupted attempt is not
// charged against MaxAttempts.
func (s *Store) RecoverStaleProcessJobs(cutoff, now time.Time) (int64, error) {
	res, err := s.db.Exec(`UPDATE process_jobs
		SET status=?, attempts=CASE WHEN attempts>0 THEN attempts-1 ELSE 0 END, next_retry_at='', updated_at=?
		WHERE status=? AND updated_at<=?`,
		JobStatusPending, formatTime(now), JobStatusRunning, formatTime(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func truncateErr(msg string) string {
	msg = strings.TrimSpace(msg)
	const max = 4000
	r := []rune(msg)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return msg
}
