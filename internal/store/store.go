package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	StatusPendingHistory  = "pending_history"
	StatusApprovedHistory = "approved_history"
	StatusArchived        = "archived"
)

type Store struct {
	db   *sql.DB
	path string
	ro   bool
}

type Session struct {
	ID         int64
	Agent      string
	SourceID   string
	SourcePath string
	SourceKind string
	Project    string
	Title      string
	StartedAt  string
	RawPath    string
	Status     string
	SourceHash string
	NoteHash   string
	BaselineAt string
	ApprovedAt string
	CreatedAt  string
	UpdatedAt  string

	OriginDeviceID string
	OwnerDeviceID  string
	OwnerInstallID string
	OwnerEpoch     int
	Timezone       string
	ParentSession  string
	RulesVersion   string
	RulesHash      string
}

type ForkGrant struct {
	Agent         string
	SourceID      string
	ParentSession string
	ExcludedCount int
	PrefixDigest  string
	Reason        string
	ConfirmedAt   string
}

type OwnershipTransfer struct {
	ID            int64
	SessionID     int64
	Agent         string
	SourceID      string
	FromDeviceID  string
	FromInstallID string
	FromEpoch     int
	ToDeviceID    string
	ToInstallID   string
	ToEpoch       int
	Status        string
	Reason        string
	CreatedAt     string
	UpdatedAt     string
}

type Message struct {
	ID           int64
	SessionID    int64
	MessageID    string
	Seq          int
	Role         string
	Time         string
	RedactedText string
	Digest       string
	Anchor       string
}

type Override struct {
	SessionID int64
	MessageID string
	Action    string
	Reason    string
	CreatedAt string
}

type ConceptDecision struct {
	SessionID int64
	ConceptID string
	Action    string
	Reason    string
	CreatedAt string
}

type Approval struct {
	ID         int64
	SessionID  int64
	SourceHash string
	ApprovedAt string
	Messages   []string
}

type GitTxn struct {
	ID        int64
	Kind      string
	Status    string
	CommitID  string
	Paths     []string
	Message   string
	Error     string
	Attempts  int
	CreatedAt string
	UpdatedAt string
}

var ErrNotFound = errors.New("not found")

func dsn(path string, ro bool) string {
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	if ro {
		q.Set("mode", "ro")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000; PRAGMA journal_mode = WAL;`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Chmod(path+suffix, 0o600)
	}
	return s, nil
}

// OpenReadOnly opens an existing database without modifying it.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000;`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: path, ro: true}, nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) migrate() error {
	if s.ro {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			agent TEXT NOT NULL,
			source_id TEXT NOT NULL,
			source_path TEXT NOT NULL,
			source_kind TEXT NOT NULL DEFAULT 'main',
			project TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL DEFAULT '',
			raw_path TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			source_hash TEXT NOT NULL DEFAULT '',
			note_hash TEXT NOT NULL DEFAULT '',
			baseline_at TEXT NOT NULL DEFAULT '',
			approved_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(agent, source_id)
		);`,
		`CREATE TABLE IF NOT EXISTS messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL,
			seq INTEGER NOT NULL,
			role TEXT NOT NULL,
			time TEXT NOT NULL DEFAULT '',
			redacted_text TEXT NOT NULL,
			digest TEXT NOT NULL,
			anchor TEXT NOT NULL,
			UNIQUE(session_id, message_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_messages_session_seq ON messages(session_id, seq);`,
		`CREATE TABLE IF NOT EXISTS message_anchors (
			session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL,
			anchor TEXT NOT NULL,
			PRIMARY KEY (session_id, message_id)
		);`,
		`CREATE TABLE IF NOT EXISTS overrides (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL,
			action TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			UNIQUE(session_id, message_id)
		);`,
		`CREATE TABLE IF NOT EXISTS concept_decisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			concept_id TEXT NOT NULL,
			action TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			UNIQUE(session_id, concept_id)
		);`,
		`CREATE TABLE IF NOT EXISTS approvals (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			source_hash TEXT NOT NULL,
			approved_at TEXT NOT NULL,
			UNIQUE(session_id, source_hash)
		);`,
		`CREATE TABLE IF NOT EXISTS approval_messages (
			approval_id INTEGER NOT NULL REFERENCES approvals(id) ON DELETE CASCADE,
			message_id TEXT NOT NULL,
			PRIMARY KEY (approval_id, message_id)
		);`,
		`CREATE TABLE IF NOT EXISTS managed_files (
			path TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			session_id INTEGER NOT NULL DEFAULT 0,
			content_hash TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS git_transactions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL,
			status TEXT NOT NULL,
			commit_id TEXT NOT NULL DEFAULT '',
			paths_json TEXT NOT NULL DEFAULT '[]',
			message TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS source_blacklist (
			path TEXT PRIMARY KEY,
			agent TEXT NOT NULL DEFAULT '',
			source_id TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS session_activity (
			agent TEXT NOT NULL,
			source_id TEXT NOT NULL,
			source_path TEXT NOT NULL DEFAULT '',
			project TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'observing',
			last_seen_at TEXT NOT NULL DEFAULT '',
			last_change_at TEXT NOT NULL DEFAULT '',
			last_event_at TEXT NOT NULL DEFAULT '',
			last_source_hash TEXT NOT NULL DEFAULT '',
			last_message_count INTEGER NOT NULL DEFAULT 0,
			last_message_ids TEXT NOT NULL DEFAULT '[]',
			needs_review INTEGER NOT NULL DEFAULT 0,
			review_reason TEXT NOT NULL DEFAULT '',
			idle_allowed INTEGER NOT NULL DEFAULT 0,
			idle_allowed_at TEXT NOT NULL DEFAULT '',
			closed_at TEXT NOT NULL DEFAULT '',
			closed_reason TEXT NOT NULL DEFAULT '',
			closed_by TEXT NOT NULL DEFAULT '',
			closed_source_hash TEXT NOT NULL DEFAULT '',
			closed_source_path TEXT NOT NULL DEFAULT '',
			closed_message_count INTEGER NOT NULL DEFAULT 0,
			closed_message_ids TEXT NOT NULL DEFAULT '[]',
			updated_at TEXT NOT NULL,
			PRIMARY KEY(agent, source_id)
		);`,
		`CREATE TABLE IF NOT EXISTS fork_grants (
			agent TEXT NOT NULL,
			source_id TEXT NOT NULL,
			parent_session TEXT NOT NULL DEFAULT '',
			excluded_count INTEGER NOT NULL DEFAULT 0,
			prefix_digest TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			confirmed_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY(agent, source_id)
		);`,
		`CREATE TABLE IF NOT EXISTS ownership_transfers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id INTEGER NOT NULL DEFAULT 0,
			agent TEXT NOT NULL DEFAULT '',
			source_id TEXT NOT NULL DEFAULT '',
			from_device_id TEXT NOT NULL DEFAULT '',
			from_install_id TEXT NOT NULL DEFAULT '',
			from_epoch INTEGER NOT NULL DEFAULT 0,
			to_device_id TEXT NOT NULL DEFAULT '',
			to_install_id TEXT NOT NULL DEFAULT '',
			to_epoch INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS schema_info (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
		`CREATE TABLE IF NOT EXISTS ingest_batches (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			device_id TEXT NOT NULL,
			bundle_sha256 TEXT NOT NULL,
			slot TEXT NOT NULL DEFAULT '',
			captured_at TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			archive_path TEXT NOT NULL DEFAULT '',
			manifest_json TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			file_count INTEGER NOT NULL DEFAULT 0,
			received_at TEXT NOT NULL,
			processed_at TEXT NOT NULL DEFAULT '',
			UNIQUE(device_id, bundle_sha256)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_ingest_batches_device_status ON ingest_batches(device_id, status);`,
		`CREATE TABLE IF NOT EXISTS raw_files (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			device_id TEXT NOT NULL,
			source_id TEXT NOT NULL,
			agent TEXT NOT NULL,
			relative_path TEXT NOT NULL,
			sha256 TEXT NOT NULL,
			size INTEGER NOT NULL,
			latest_batch_id INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL,
			UNIQUE(device_id, source_id, relative_path)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_raw_files_sha ON raw_files(sha256);`,
		`CREATE TABLE IF NOT EXISTS raw_blobs (
			sha256 TEXT PRIMARY KEY,
			size INTEGER NOT NULL,
			path TEXT NOT NULL,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS process_jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL,
			device_id TEXT NOT NULL,
			batch_id INTEGER NOT NULL,
			status TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			next_retry_at TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(kind, batch_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_process_jobs_status ON process_jobs(status, next_retry_at);`,
		`CREATE TABLE IF NOT EXISTS devices (
			device_id TEXT PRIMARY KEY,
			device_name TEXT NOT NULL DEFAULT '',
			last_seen_at TEXT NOT NULL DEFAULT '',
			last_slot TEXT NOT NULL DEFAULT '',
			last_bundle_sha256 TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);`,
		`INSERT INTO schema_info(key, value) VALUES ('version', '4') ON CONFLICT(key) DO UPDATE SET value=excluded.value;`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// Forward-compatible additive migration for databases created by P0/P1.
	columns := []struct{ name, def string }{
		{"origin_device_id", "TEXT NOT NULL DEFAULT ''"},
		{"owner_device_id", "TEXT NOT NULL DEFAULT ''"},
		{"owner_install_id", "TEXT NOT NULL DEFAULT ''"},
		{"owner_epoch", "INTEGER NOT NULL DEFAULT 0"},
		{"timezone", "TEXT NOT NULL DEFAULT ''"},
		{"parent_session", "TEXT NOT NULL DEFAULT ''"},
		{"rules_version", "TEXT NOT NULL DEFAULT ''"},
		{"rules_hash", "TEXT NOT NULL DEFAULT ''"},
	}
	for _, c := range columns {
		if err := s.ensureColumn("sessions", c.name, c.def); err != nil {
			return err
		}
	}
	if err := s.migrateP1CD(); err != nil {
		return err
	}
	return s.migrateTags()
}

func (s *Store) ensureColumn(table, column, def string) error {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if _, err := s.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + def); err != nil {
		return fmt.Errorf("migrate add %s.%s: %w", table, column, err)
	}
	return nil
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// BlacklistSource records a source path (DSH session directory or Pi session
// file) that future scans must skip without re-evaluating it.
func (s *Store) BlacklistSource(path, agent, sourceID, reason string) error {
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || path == "." {
		return fmt.Errorf("blacklist source: empty path")
	}
	_, err := s.db.Exec(`INSERT INTO source_blacklist(path, agent, source_id, reason, created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET agent=excluded.agent, source_id=excluded.source_id, reason=excluded.reason, created_at=excluded.created_at`,
		path, agent, sourceID, reason, nowRFC3339())
	return err
}

// ListBlacklistedPaths returns all blacklisted source paths.
func (s *Store) ListBlacklistedPaths() (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT path FROM source_blacklist`)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[filepath.Clean(p)] = true
	}
	return out, rows.Err()
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) GetMeta(key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

const sessionCols = `id, agent, source_id, source_path, source_kind, project, title, started_at, raw_path, status, source_hash, note_hash, baseline_at, approved_at, created_at, updated_at, origin_device_id, owner_device_id, owner_install_id, owner_epoch, timezone, parent_session, rules_version, rules_hash`

func scanSession(sc interface{ Scan(...any) error }) (*Session, error) {
	var x Session
	err := sc.Scan(&x.ID, &x.Agent, &x.SourceID, &x.SourcePath, &x.SourceKind, &x.Project, &x.Title, &x.StartedAt, &x.RawPath, &x.Status, &x.SourceHash, &x.NoteHash, &x.BaselineAt, &x.ApprovedAt, &x.CreatedAt, &x.UpdatedAt, &x.OriginDeviceID, &x.OwnerDeviceID, &x.OwnerInstallID, &x.OwnerEpoch, &x.Timezone, &x.ParentSession, &x.RulesVersion, &x.RulesHash)
	if err != nil {
		return nil, err
	}
	return &x, nil
}

func (s *Store) ListSessions() ([]Session, error) {
	rows, err := s.db.Query(`SELECT ` + sessionCols + ` FROM sessions ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

func (s *Store) ListSessionsByStatus(status string) ([]Session, error) {
	rows, err := s.db.Query(`SELECT `+sessionCols+` FROM sessions WHERE status=? ORDER BY id`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

func (s *Store) GetSessionByID(id int64) (*Session, error) {
	x, err := scanSession(s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return x, err
}

func (s *Store) GetSessionBySource(agent, sourceID string) (*Session, error) {
	x, err := scanSession(s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE agent=? AND source_id=?`, agent, sourceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return x, err
}

// ResolveSession resolves a full source id, unique prefix, or numeric internal id.
func (s *Store) ResolveSession(key string) (*Session, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, fmt.Errorf("empty session id")
	}
	if x, err := scanSession(s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE source_id=? ORDER BY id LIMIT 1`, key)); err == nil {
		// Ensure prefix isn't ambiguous with another session carrying the exact same id.
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE source_id=?`, key).Scan(&n)
		if n <= 1 {
			return x, nil
		}
	}
	rows, err := s.db.Query(`SELECT `+sessionCols+` FROM sessions WHERE source_id LIKE ? ORDER BY id`, key+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		matches = append(matches, *x)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("session id %q is ambiguous (%d matches)", key, len(matches))
	}
	// numeric internal id fallback
	var id int64
	if _, err := fmt.Sscanf(key, "%d", &id); err == nil {
		if x, err := s.GetSessionByID(id); err == nil {
			return x, nil
		}
	}
	return nil, ErrNotFound
}

func (s *Store) InsertSession(x Session) (int64, error) {
	now := nowRFC3339()
	if x.CreatedAt == "" {
		x.CreatedAt = now
	}
	if x.UpdatedAt == "" {
		x.UpdatedAt = now
	}
	res, err := s.db.Exec(`INSERT INTO sessions(agent, source_id, source_path, source_kind, project, title, started_at, raw_path, status, source_hash, note_hash, baseline_at, approved_at, created_at, updated_at, origin_device_id, owner_device_id, owner_install_id, owner_epoch, timezone, parent_session, rules_version, rules_hash)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.Agent, x.SourceID, x.SourcePath, x.SourceKind, x.Project, x.Title, x.StartedAt, x.RawPath, x.Status, x.SourceHash, x.NoteHash, x.BaselineAt, x.ApprovedAt, x.CreatedAt, x.UpdatedAt, x.OriginDeviceID, x.OwnerDeviceID, x.OwnerInstallID, x.OwnerEpoch, x.Timezone, x.ParentSession, x.RulesVersion, x.RulesHash)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateSession(x *Session) error {
	x.UpdatedAt = nowRFC3339()
	_, err := s.db.Exec(`UPDATE sessions SET source_path=?, source_kind=?, project=?, title=?, started_at=?, raw_path=?, status=?, source_hash=?, note_hash=?, baseline_at=?, approved_at=?, updated_at=?, origin_device_id=?, owner_device_id=?, owner_install_id=?, owner_epoch=?, timezone=?, parent_session=?, rules_version=?, rules_hash=? WHERE id=?`,
		x.SourcePath, x.SourceKind, x.Project, x.Title, x.StartedAt, x.RawPath, x.Status, x.SourceHash, x.NoteHash, x.BaselineAt, x.ApprovedAt, x.UpdatedAt, x.OriginDeviceID, x.OwnerDeviceID, x.OwnerInstallID, x.OwnerEpoch, x.Timezone, x.ParentSession, x.RulesVersion, x.RulesHash, x.ID)
	return err
}

func (s *Store) SaveMessages(sessionID int64, msgs []Message) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE session_id=?`, sessionID); err != nil {
		return err
	}
	for _, m := range msgs {
		if _, err := tx.Exec(`INSERT INTO messages(session_id, message_id, seq, role, time, redacted_text, digest, anchor) VALUES(?,?,?,?,?,?,?,?)`,
			sessionID, m.MessageID, m.Seq, m.Role, m.Time, m.RedactedText, m.Digest, m.Anchor); err != nil {
			return err
		}
		if strings.TrimSpace(m.Anchor) != "" {
			if _, err := tx.Exec(`INSERT INTO message_anchors(session_id, message_id, anchor) VALUES(?,?,?)
				ON CONFLICT(session_id, message_id) DO NOTHING`, sessionID, m.MessageID, m.Anchor); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// ListMessageAnchors returns every anchor ever assigned within a session,
// including messages later removed from the live source, so anchors are never
// reused for another message.
func (s *Store) ListMessageAnchors(sessionID int64) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT message_id, anchor FROM message_anchors WHERE session_id=?`, sessionID)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return map[string]string{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, anchor string
		if err := rows.Scan(&id, &anchor); err != nil {
			return nil, err
		}
		out[id] = anchor
	}
	return out, rows.Err()
}

func (s *Store) ListMessages(sessionID int64) ([]Message, error) {
	rows, err := s.db.Query(`SELECT id, session_id, message_id, seq, role, time, redacted_text, digest, anchor FROM messages WHERE session_id=? ORDER BY seq, id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.SessionID, &m.MessageID, &m.Seq, &m.Role, &m.Time, &m.RedactedText, &m.Digest, &m.Anchor); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) SetMessageOverride(sessionID int64, messageID, action, reason string) error {
	if action != "include" && action != "exclude" {
		return fmt.Errorf("override action must be include or exclude")
	}
	_, err := s.db.Exec(`INSERT INTO overrides(session_id, message_id, action, reason, created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(session_id, message_id) DO UPDATE SET action=excluded.action, reason=excluded.reason, created_at=excluded.created_at`,
		sessionID, messageID, action, reason, nowRFC3339())
	return err
}

func (s *Store) DeleteMessageOverride(sessionID int64, messageID string) error {
	_, err := s.db.Exec(`DELETE FROM overrides WHERE session_id=? AND message_id=?`, sessionID, messageID)
	return err
}

func (s *Store) ListMessageOverrides(sessionID int64) ([]Override, error) {
	rows, err := s.db.Query(`SELECT session_id, message_id, action, reason, created_at FROM overrides WHERE session_id=? ORDER BY message_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Override
	for rows.Next() {
		var o Override
		if err := rows.Scan(&o.SessionID, &o.MessageID, &o.Action, &o.Reason, &o.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *Store) SetConceptDecision(sessionID int64, conceptID, action, reason string) error {
	if action != "include" && action != "exclude" {
		return fmt.Errorf("concept action must be include or exclude")
	}
	_, err := s.db.Exec(`INSERT INTO concept_decisions(session_id, concept_id, action, reason, created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(session_id, concept_id) DO UPDATE SET action=excluded.action, reason=excluded.reason, created_at=excluded.created_at`,
		sessionID, conceptID, action, reason, nowRFC3339())
	return err
}

func (s *Store) DeleteConceptDecision(sessionID int64, conceptID string) error {
	_, err := s.db.Exec(`DELETE FROM concept_decisions WHERE session_id=? AND concept_id=?`, sessionID, conceptID)
	return err
}

func (s *Store) ListConceptDecisions(sessionID int64) ([]ConceptDecision, error) {
	rows, err := s.db.Query(`SELECT session_id, concept_id, action, reason, created_at FROM concept_decisions WHERE session_id=? ORDER BY concept_id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConceptDecision
	for rows.Next() {
		var d ConceptDecision
		if err := rows.Scan(&d.SessionID, &d.ConceptID, &d.Action, &d.Reason, &d.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) RecordApproval(sessionID int64, sourceHash string, messageIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := nowRFC3339()
	res, err := tx.Exec(`INSERT INTO approvals(session_id, source_hash, approved_at) VALUES(?,?,?)
		ON CONFLICT(session_id, source_hash) DO UPDATE SET approved_at=excluded.approved_at`, sessionID, sourceHash, at)
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	var approvalID int64
	if id > 0 {
		approvalID = id
	} else {
		if err := tx.QueryRow(`SELECT id FROM approvals WHERE session_id=? AND source_hash=?`, sessionID, sourceHash).Scan(&approvalID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM approval_messages WHERE approval_id=?`, approvalID); err != nil {
		return err
	}
	for _, mid := range messageIDs {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO approval_messages(approval_id, message_id) VALUES(?,?)`, approvalID, mid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) HasApproval(sessionID int64, sourceHash string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM approvals WHERE session_id=? AND source_hash=?`, sessionID, sourceHash).Scan(&n)
	return n > 0, err
}

func (s *Store) GetManagedFile(path string) (hash, kind string, ok bool, err error) {
	err = s.db.QueryRow(`SELECT content_hash, kind FROM managed_files WHERE path=?`, path).Scan(&hash, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return hash, kind, true, nil
}

func (s *Store) SetManagedFile(path, kind string, sessionID int64, hash string) error {
	_, err := s.db.Exec(`INSERT INTO managed_files(path, kind, session_id, content_hash, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET kind=excluded.kind, session_id=excluded.session_id, content_hash=excluded.content_hash, updated_at=excluded.updated_at`,
		path, kind, sessionID, hash, nowRFC3339())
	return err
}

func (s *Store) ListManagedFiles() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT path, content_hash FROM managed_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var p, h string
		if err := rows.Scan(&p, &h); err != nil {
			return nil, err
		}
		out[p] = h
	}
	return out, rows.Err()
}

func (s *Store) InsertGitTxn(kind, status string, paths []string, message, errText string) (int64, error) {
	b, _ := json.Marshal(paths)
	now := nowRFC3339()
	res, err := s.db.Exec(`INSERT INTO git_transactions(kind, status, paths_json, message, error, created_at, updated_at) VALUES(?,?,?,?,?,?,?)`,
		kind, status, string(b), message, errText, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateGitTxn(id int64, status, commitID, errText string) error {
	_, err := s.db.Exec(`UPDATE git_transactions SET status=?, commit_id=?, error=?, updated_at=? WHERE id=?`, status, commitID, errText, nowRFC3339(), id)
	return err
}

func (s *Store) LatestGitTxn() (*GitTxn, error) {
	var x GitTxn
	var paths string
	err := s.db.QueryRow(`SELECT id, kind, status, commit_id, paths_json, message, error, created_at, updated_at FROM git_transactions ORDER BY id DESC LIMIT 1`).
		Scan(&x.ID, &x.Kind, &x.Status, &x.CommitID, &paths, &x.Message, &x.Error, &x.CreatedAt, &x.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(paths), &x.Paths)
	return &x, nil
}

func FileSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

// BackupTo writes a consistent snapshot of the database using VACUUM INTO.
// The target is written atomically so a partial backup never replaces a path.
func (s *Store) BackupTo(path string) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("backup path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create backup dir: %w", err)
	}
	tmp := fmt.Sprintf("%s.tmp-%d", path, time.Now().UnixNano())
	_ = os.Remove(tmp)
	escaped := strings.ReplaceAll(tmp, "'", "''")
	if _, err := s.db.Exec(`VACUUM INTO '` + escaped + `'`); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("backup database: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("finalize backup: %w", err)
	}
	return nil
}

func (s *Store) GetForkGrant(agent, sourceID string) (*ForkGrant, error) {
	var g ForkGrant
	err := s.db.QueryRow(`SELECT agent, source_id, parent_session, excluded_count, prefix_digest, reason, confirmed_at FROM fork_grants WHERE agent=? AND source_id=?`, agent, sourceID).
		Scan(&g.Agent, &g.SourceID, &g.ParentSession, &g.ExcludedCount, &g.PrefixDigest, &g.Reason, &g.ConfirmedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *Store) SetForkGrant(g *ForkGrant) error {
	if g == nil {
		return fmt.Errorf("fork grant is nil")
	}
	if g.ConfirmedAt == "" {
		g.ConfirmedAt = nowRFC3339()
	}
	_, err := s.db.Exec(`INSERT INTO fork_grants(agent, source_id, parent_session, excluded_count, prefix_digest, reason, confirmed_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(agent, source_id) DO UPDATE SET parent_session=excluded.parent_session, excluded_count=excluded.excluded_count,
		prefix_digest=excluded.prefix_digest, reason=excluded.reason, confirmed_at=excluded.confirmed_at`,
		g.Agent, g.SourceID, g.ParentSession, g.ExcludedCount, g.PrefixDigest, g.Reason, g.ConfirmedAt)
	return err
}

func (s *Store) DeleteForkGrant(agent, sourceID string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM fork_grants WHERE agent=? AND source_id=?`, agent, sourceID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ListForkGrants() ([]ForkGrant, error) {
	rows, err := s.db.Query(`SELECT agent, source_id, parent_session, excluded_count, prefix_digest, reason, confirmed_at FROM fork_grants ORDER BY agent, source_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ForkGrant
	for rows.Next() {
		var g ForkGrant
		if err := rows.Scan(&g.Agent, &g.SourceID, &g.ParentSession, &g.ExcludedCount, &g.PrefixDigest, &g.Reason, &g.ConfirmedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) CreateOwnershipTransfer(t *OwnershipTransfer) (int64, error) {
	if t == nil {
		return 0, fmt.Errorf("ownership transfer is nil")
	}
	now := nowRFC3339()
	if t.CreatedAt == "" {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	res, err := s.db.Exec(`INSERT INTO ownership_transfers(session_id, agent, source_id, from_device_id, from_install_id, from_epoch, to_device_id, to_install_id, to_epoch, status, reason, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.SessionID, t.Agent, t.SourceID, t.FromDeviceID, t.FromInstallID, t.FromEpoch, t.ToDeviceID, t.ToInstallID, t.ToEpoch, t.Status, t.Reason, t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	t.ID = id
	return id, err
}

func (s *Store) UpdateOwnershipTransferStatus(id int64, status string) error {
	_, err := s.db.Exec(`UPDATE ownership_transfers SET status=?, updated_at=? WHERE id=?`, status, nowRFC3339(), id)
	return err
}

func (s *Store) LatestOwnershipTransfer(agent, sourceID string) (*OwnershipTransfer, error) {
	var t OwnershipTransfer
	err := s.db.QueryRow(`SELECT id, session_id, agent, source_id, from_device_id, from_install_id, from_epoch, to_device_id, to_install_id, to_epoch, status, reason, created_at, updated_at
		FROM ownership_transfers WHERE agent=? AND source_id=? ORDER BY id DESC LIMIT 1`, agent, sourceID).
		Scan(&t.ID, &t.SessionID, &t.Agent, &t.SourceID, &t.FromDeviceID, &t.FromInstallID, &t.FromEpoch, &t.ToDeviceID, &t.ToInstallID, &t.ToEpoch, &t.Status, &t.Reason, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) ListOwnershipTransfers(agent, sourceID string) ([]OwnershipTransfer, error) {
	rows, err := s.db.Query(`SELECT id, session_id, agent, source_id, from_device_id, from_install_id, from_epoch, to_device_id, to_install_id, to_epoch, status, reason, created_at, updated_at
		FROM ownership_transfers WHERE agent=? AND source_id=? ORDER BY id`, agent, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnershipTransfer
	for rows.Next() {
		var t OwnershipTransfer
		if err := rows.Scan(&t.ID, &t.SessionID, &t.Agent, &t.SourceID, &t.FromDeviceID, &t.FromInstallID, &t.FromEpoch, &t.ToDeviceID, &t.ToInstallID, &t.ToEpoch, &t.Status, &t.Reason, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
