package store

import (
	"database/sql"
	"errors"
	"strings"
)

const (
	ActivityObserving = "observing"
	ActivityActive    = "active"
	ActivityIdle      = "idle"
	ActivityClosed    = "closed"
)

// SessionActivity records the durable observation state used by scheduled
// scans to decide whether a source snapshot is stable enough to archive/update.
// It never stores raw message text; MessageIDs are parser-defined identities.
type SessionActivity struct {
	Agent              string
	SourceID           string
	SourcePath         string
	Project            string
	State              string
	LastSeenAt         string
	LastChangeAt       string
	LastEventAt        string
	LastSourceHash     string
	LastMessageCount   int
	LastMessageIDs     string
	NeedsReview        bool
	ReviewReason       string
	IdleAllowed        bool
	IdleAllowedAt      string
	ClosedAt           string
	ClosedReason       string
	ClosedBy           string
	ClosedSourceHash   string
	ClosedSourcePath   string
	ClosedMessageCount int
	ClosedMessageIDs   string
	UpdatedAt          string
}

const activityCols = `agent, source_id, source_path, project, state, last_seen_at, last_change_at, last_event_at, last_source_hash, last_message_count, last_message_ids, needs_review, review_reason, idle_allowed, idle_allowed_at, closed_at, closed_reason, closed_by, closed_source_hash, closed_source_path, closed_message_count, closed_message_ids, updated_at`

func scanActivity(sc interface{ Scan(...any) error }) (*SessionActivity, error) {
	var a SessionActivity
	var needsReview, idleAllowed int
	err := sc.Scan(
		&a.Agent, &a.SourceID, &a.SourcePath, &a.Project, &a.State,
		&a.LastSeenAt, &a.LastChangeAt, &a.LastEventAt, &a.LastSourceHash,
		&a.LastMessageCount, &a.LastMessageIDs, &needsReview, &a.ReviewReason,
		&idleAllowed, &a.IdleAllowedAt, &a.ClosedAt, &a.ClosedReason, &a.ClosedBy,
		&a.ClosedSourceHash, &a.ClosedSourcePath, &a.ClosedMessageCount,
		&a.ClosedMessageIDs, &a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	a.NeedsReview = needsReview != 0
	a.IdleAllowed = idleAllowed != 0
	if a.LastMessageIDs == "" {
		a.LastMessageIDs = "[]"
	}
	if a.ClosedMessageIDs == "" {
		a.ClosedMessageIDs = "[]"
	}
	return &a, nil
}

// GetSessionActivity returns one session's observation row, or ErrNotFound.
func (s *Store) GetSessionActivity(agent, sourceID string) (*SessionActivity, error) {
	row := s.db.QueryRow(`SELECT `+activityCols+` FROM session_activity WHERE agent=? AND source_id=?`, agent, sourceID)
	a, err := scanActivity(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return a, nil
}

// ListSessionActivities returns all observation rows ordered by identity.
func (s *Store) ListSessionActivities() ([]SessionActivity, error) {
	rows, err := s.db.Query(`SELECT ` + activityCols + ` FROM session_activity ORDER BY agent, source_id`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []SessionActivity
	for rows.Next() {
		a, err := scanActivity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// UpsertSessionActivity stores the latest observation state.
func (s *Store) UpsertSessionActivity(a *SessionActivity) error {
	if a == nil {
		return errors.New("upsert session activity: nil")
	}
	if a.State == "" {
		a.State = ActivityObserving
	}
	if a.LastMessageIDs == "" {
		a.LastMessageIDs = "[]"
	}
	if a.ClosedMessageIDs == "" {
		a.ClosedMessageIDs = "[]"
	}
	_, err := s.db.Exec(`INSERT INTO session_activity(`+activityCols+`)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(agent, source_id) DO UPDATE SET
			source_path=excluded.source_path,
			project=excluded.project,
			state=excluded.state,
			last_seen_at=excluded.last_seen_at,
			last_change_at=excluded.last_change_at,
			last_event_at=excluded.last_event_at,
			last_source_hash=excluded.last_source_hash,
			last_message_count=excluded.last_message_count,
			last_message_ids=excluded.last_message_ids,
			needs_review=excluded.needs_review,
			review_reason=excluded.review_reason,
			idle_allowed=excluded.idle_allowed,
			idle_allowed_at=excluded.idle_allowed_at,
			closed_at=excluded.closed_at,
			closed_reason=excluded.closed_reason,
			closed_by=excluded.closed_by,
			closed_source_hash=excluded.closed_source_hash,
			closed_source_path=excluded.closed_source_path,
			closed_message_count=excluded.closed_message_count,
			closed_message_ids=excluded.closed_message_ids,
			updated_at=excluded.updated_at`,
		a.Agent, a.SourceID, a.SourcePath, a.Project, a.State,
		a.LastSeenAt, a.LastChangeAt, a.LastEventAt, a.LastSourceHash,
		a.LastMessageCount, a.LastMessageIDs, boolInt(a.NeedsReview), a.ReviewReason,
		boolInt(a.IdleAllowed), a.IdleAllowedAt,
		a.ClosedAt, a.ClosedReason, a.ClosedBy, a.ClosedSourceHash,
		a.ClosedSourcePath, a.ClosedMessageCount, a.ClosedMessageIDs, a.UpdatedAt)
	return err
}

// DeleteSessionActivity removes one observation row.
func (s *Store) DeleteSessionActivity(agent, sourceID string) error {
	_, err := s.db.Exec(`DELETE FROM session_activity WHERE agent=? AND source_id=?`, agent, sourceID)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
