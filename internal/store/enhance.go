package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrBudgetExhausted = errors.New("model daily call budget exhausted")
	ErrCallAlreadyMade = errors.New("model request key already reserved or completed")
)

type ModelSuggestion struct {
	Agent      string
	SourceID   string
	ConceptID  string
	RelationID string
	Name       string
	Category   string
	Target     string
	Evidence   []string
	Confidence float64
	Status     string // pending | approved | rejected
	Reason     string
	CreatedAt  string
	UpdatedAt  string
}

type BackfillRun struct {
	ID           int64
	VocabVersion int
	VocabHash    string
	Scope        string
	Status       string
	LastSession  int64
	Processed    int
	Changed      int
	ModelCalls   int
	CreatedAt    string
	UpdatedAt    string
}

func (s *Store) migrateP1CD() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS model_calls (
			device_id TEXT NOT NULL,
			utc_day TEXT NOT NULL,
			request_key TEXT NOT NULL,
			provider TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'reserved',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(device_id, utc_day, request_key)
		);`,
		`CREATE TABLE IF NOT EXISTS model_cache (
			request_key TEXT PRIMARY KEY,
			response_json TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS model_suggestions (
			agent TEXT NOT NULL,
			source_id TEXT NOT NULL,
			concept_id TEXT NOT NULL,
			relation_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '',
			target TEXT NOT NULL DEFAULT '',
			evidence_json TEXT NOT NULL DEFAULT '[]',
			confidence REAL NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY(agent, source_id, concept_id, relation_id)
		);`,
		`CREATE TABLE IF NOT EXISTS backfill_runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			vocab_version INTEGER NOT NULL,
			vocab_hash TEXT NOT NULL DEFAULT '',
			scope TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'running',
			last_session INTEGER NOT NULL DEFAULT 0,
			processed INTEGER NOT NULL DEFAULT 0,
			changed INTEGER NOT NULL DEFAULT 0,
			model_calls INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate p1cd: %w", err)
		}
	}
	if err := s.ensureColumn("git_transactions", "attempts", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn("model_suggestions", "name", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return s.ensureColumn("model_suggestions", "category", "TEXT NOT NULL DEFAULT ''")
}

// ReserveModelCall atomically reserves one external model call for a device
// UTC day. A request key can only be reserved once even after timeout or
// restart, and rows are never deleted or reset to restore quota.
func (s *Store) ReserveModelCall(deviceID, utcDay, requestKey, provider, model string, budget int) error {
	if budget < 0 {
		return fmt.Errorf("invalid model budget %d", budget)
	}
	// Pin the single SQLite connection for the whole explicit transaction.
	// Without this, concurrent callers sharing the pool could execute BEGIN on
	// the same connection while another transaction is open.
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	var existing int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_calls WHERE device_id=? AND utc_day=? AND request_key=?`, deviceID, utcDay, requestKey).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return ErrCallAlreadyMade
	}
	var used int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_calls WHERE device_id=? AND utc_day=?`, deviceID, utcDay).Scan(&used); err != nil {
		return err
	}
	if used >= budget {
		return ErrBudgetExhausted
	}
	now := nowRFC3339()
	if _, err := conn.ExecContext(ctx, `INSERT INTO model_calls(device_id, utc_day, request_key, provider, model, status, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?)`,
		deviceID, utcDay, requestKey, provider, model, "reserved", now, now); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

func (s *Store) UpdateModelCallStatus(deviceID, utcDay, requestKey, status string) error {
	_, err := s.db.Exec(`UPDATE model_calls SET status=?, updated_at=? WHERE device_id=? AND utc_day=? AND request_key=?`, status, nowRFC3339(), deviceID, utcDay, requestKey)
	return err
}

func (s *Store) ModelCallsUsed(deviceID, utcDay string) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM model_calls WHERE device_id=? AND utc_day=?`, deviceID, utcDay).Scan(&n)
	return n, err
}

func (s *Store) GetModelCache(requestKey string) ([]byte, bool, error) {
	var data string
	err := s.db.QueryRow(`SELECT response_json FROM model_cache WHERE request_key=?`, requestKey).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(data), true, nil
}

func (s *Store) PutModelCache(requestKey string, response []byte) error {
	now := nowRFC3339()
	_, err := s.db.Exec(`INSERT INTO model_cache(request_key, response_json, created_at, updated_at) VALUES(?,?,?,?)
		ON CONFLICT(request_key) DO UPDATE SET response_json=excluded.response_json, updated_at=excluded.updated_at`,
		requestKey, string(response), now, now)
	return err
}

func (s *Store) UpsertModelSuggestion(x *ModelSuggestion) error {
	if x == nil || strings.TrimSpace(x.Agent) == "" || strings.TrimSpace(x.SourceID) == "" || strings.TrimSpace(x.ConceptID) == "" {
		return errors.New("invalid model suggestion")
	}
	if x.Name == "" && x.Category == "" && x.RelationID == "" && x.Target != "" {
		// Partial suggestions are validated by the caller; keep raw fields.
	}
	if x.Status == "" {
		x.Status = "pending"
	}
	if x.Evidence == nil {
		x.Evidence = []string{}
	}
	ev, _ := json.Marshal(x.Evidence)
	now := nowRFC3339()
	_, err := s.db.Exec(`INSERT INTO model_suggestions(agent, source_id, concept_id, relation_id, name, category, target, evidence_json, confidence, status, reason, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(agent, source_id, concept_id, relation_id) DO UPDATE SET
			name=excluded.name, category=excluded.category, target=excluded.target, evidence_json=excluded.evidence_json, confidence=excluded.confidence,
			status=excluded.status, reason=excluded.reason, updated_at=excluded.updated_at`,
		x.Agent, x.SourceID, x.ConceptID, x.RelationID, x.Name, x.Category, x.Target, string(ev), x.Confidence, x.Status, x.Reason, now, now)
	return err
}

func scanModelSuggestion(sc interface{ Scan(...any) error }) (*ModelSuggestion, error) {
	var x ModelSuggestion
	var ev string
	if err := sc.Scan(&x.Agent, &x.SourceID, &x.ConceptID, &x.RelationID, &x.Name, &x.Category, &x.Target, &ev, &x.Confidence, &x.Status, &x.Reason, &x.CreatedAt, &x.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(ev), &x.Evidence)
	if x.Evidence == nil {
		x.Evidence = []string{}
	}
	return &x, nil
}

const suggestionCols = `agent, source_id, concept_id, relation_id, name, category, target, evidence_json, confidence, status, reason, created_at, updated_at`

func (s *Store) ListModelSuggestions(agent, sourceID string) ([]ModelSuggestion, error) {
	rows, err := s.db.Query(`SELECT `+suggestionCols+` FROM model_suggestions WHERE agent=? AND source_id=? ORDER BY concept_id, relation_id`, agent, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelSuggestion
	for rows.Next() {
		x, err := scanModelSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

func (s *Store) SetModelSuggestionStatus(agent, sourceID, conceptID, relationID, status, reason string) error {
	res, err := s.db.Exec(`UPDATE model_suggestions SET status=?, reason=?, updated_at=? WHERE agent=? AND source_id=? AND concept_id=? AND relation_id=?`,
		status, reason, nowRFC3339(), agent, sourceID, conceptID, relationID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListApprovedModelSuggestions(agent, sourceID string) ([]ModelSuggestion, error) {
	rows, err := s.db.Query(`SELECT `+suggestionCols+` FROM model_suggestions WHERE agent=? AND source_id=? AND status='approved' ORDER BY concept_id, relation_id`, agent, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelSuggestion
	for rows.Next() {
		x, err := scanModelSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

func (s *Store) PendingGitTxns() ([]GitTxn, error) {
	rows, err := s.db.Query(`SELECT id, kind, status, commit_id, paths_json, message, error, attempts, created_at, updated_at FROM git_transactions
		WHERE status IN ('pending','prepared','written','committed','failed') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GitTxn
	for rows.Next() {
		var x GitTxn
		var paths string
		if err := rows.Scan(&x.ID, &x.Kind, &x.Status, &x.CommitID, &paths, &x.Message, &x.Error, &x.Attempts, &x.CreatedAt, &x.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(paths), &x.Paths)
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) IncrementGitTxnAttempt(id int64, status, commitID, errText string) error {
	_, err := s.db.Exec(`UPDATE git_transactions SET status=?, commit_id=CASE WHEN ?<>'' THEN ? ELSE commit_id END, error=?, attempts=attempts+1, updated_at=? WHERE id=?`,
		status, commitID, commitID, errText, nowRFC3339(), id)
	return err
}

func (s *Store) CreateBackfillRun(vocabVersion int, vocabHash, scope string) (int64, error) {
	now := nowRFC3339()
	res, err := s.db.Exec(`INSERT INTO backfill_runs(vocab_version, vocab_hash, scope, status, created_at, updated_at) VALUES(?,?,?,?,?,?)`,
		vocabVersion, vocabHash, scope, "running", now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateBackfillRun(id int64, status string, lastSession int64, processed, changed, calls int) error {
	_, err := s.db.Exec(`UPDATE backfill_runs SET status=?, last_session=?, processed=?, changed=?, model_calls=?, updated_at=? WHERE id=?`,
		status, lastSession, processed, changed, calls, nowRFC3339(), id)
	return err
}

func scanBackfillRun(sc interface{ Scan(...any) error }) (*BackfillRun, error) {
	var x BackfillRun
	err := sc.Scan(&x.ID, &x.VocabVersion, &x.VocabHash, &x.Scope, &x.Status, &x.LastSession, &x.Processed, &x.Changed, &x.ModelCalls, &x.CreatedAt, &x.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &x, nil
}

const backfillCols = `id, vocab_version, vocab_hash, scope, status, last_session, processed, changed, model_calls, created_at, updated_at`

func (s *Store) LatestBackfillRun(status string) (*BackfillRun, error) {
	q := `SELECT ` + backfillCols + ` FROM backfill_runs`
	var args []any
	if status != "" {
		q += ` WHERE status=?`
		args = append(args, status)
	}
	q += ` ORDER BY id DESC LIMIT 1`
	x, err := scanBackfillRun(s.db.QueryRow(q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return x, err
}

// ModelSuggestionCounts returns the number of stored enhancement suggestions
// grouped by status (pending, approved, rejected).
func (s *Store) ModelSuggestionCounts() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM model_suggestions GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		counts[status] = n
	}
	return counts, rows.Err()
}
