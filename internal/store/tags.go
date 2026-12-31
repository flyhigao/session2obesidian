package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// TechTaxonomyEntry is one normalized technology or topic candidate used for
// model-assisted session tagging.
type TechTaxonomyEntry struct {
	CanonicalID string
	Source      string
	SourceID    string
	Name        string
	DisplayName string
	Description string
	Category    string
	Aliases     []string
	Lifecycle   string
	Popularity  string
	Tag         string
	UpdatedAt   string
}

// TagEvidence is a verified message excerpt supporting a semantic tag.
type TagEvidence struct {
	MessageID string `json:"message_id"`
	Quote     string `json:"quote"`
}

// SessionTechTag is one persisted semantic tag attached to a session.
type SessionTechTag struct {
	SessionID    int64
	CanonicalID  string
	Name         string
	Tag          string
	Source       string
	Category     string
	Role         string
	Action       string
	Evidence     []string
	EvidenceRefs []TagEvidence
	Confidence   float64
	UpdatedAt    string
}

// SessionTagState records which inputs produced a session's current tags.
type SessionTagState struct {
	SessionID       int64
	SourceHash      string
	TaxonomyVersion string
	PromptVersion   string
	Model           string
	Status          string
	Error           string
	UpdatedAt       string
}

// migrateTags adds P4 semantic tagging storage and advances schema_info.
func (s *Store) migrateTags() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS tech_taxonomy (
			canonical_id TEXT PRIMARY KEY,
			source TEXT NOT NULL,
			source_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			display_name TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '',
			aliases_json TEXT NOT NULL DEFAULT '[]',
			lifecycle TEXT NOT NULL DEFAULT '',
			popularity TEXT NOT NULL DEFAULT '',
			tag TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_tech_taxonomy_tag ON tech_taxonomy(tag);`,
		`CREATE TABLE IF NOT EXISTS session_tech_tags (
			session_id INTEGER NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			canonical_id TEXT NOT NULL,
			name TEXT NOT NULL,
			tag TEXT NOT NULL,
			source TEXT NOT NULL,
			category TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'primary',
			action TEXT NOT NULL DEFAULT '',
			evidence_json TEXT NOT NULL DEFAULT '[]',
			evidence_refs_json TEXT NOT NULL DEFAULT '[]',
			confidence REAL NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (session_id, canonical_id)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_session_tech_tags_tag ON session_tech_tags(tag);`,
		`CREATE TABLE IF NOT EXISTS tag_generation_cache (
			cache_key TEXT PRIMARY KEY,
			response_json TEXT NOT NULL,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS session_tag_state (
			session_id INTEGER PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
			source_hash TEXT NOT NULL DEFAULT '',
			taxonomy_version TEXT NOT NULL DEFAULT '',
			prompt_version TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL
		);`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate tags: %w", err)
		}
	}
	for _, col := range []struct{ name, def string }{
		{"role", "TEXT NOT NULL DEFAULT 'primary'"},
		{"action", "TEXT NOT NULL DEFAULT ''"},
		{"evidence_refs_json", "TEXT NOT NULL DEFAULT '[]'"},
	} {
		if err := s.ensureColumn("session_tech_tags", col.name, col.def); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`INSERT INTO schema_info(key, value) VALUES ('version', '6') ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	return err
}

// ReplaceTechTaxonomy atomically replaces all taxonomy rows and updates the
// version metadata read by the tagging service.
func (s *Store) ReplaceTechTaxonomy(entries []TechTaxonomyEntry, version string, counts map[string]int, syncedAt string) error {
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
	now := nowRFC3339()
	// Keep model-created extension entries across taxonomy refreshes; official
	// entries are always replaced atomically from the downloaded sources.
	if _, err := conn.ExecContext(ctx, `DELETE FROM tech_taxonomy WHERE source <> 'model-extension'`); err != nil {
		return err
	}
	stmt, err := conn.PrepareContext(ctx, `INSERT INTO tech_taxonomy(canonical_id, source, source_id, name, display_name, description, category, aliases_json, lifecycle, popularity, tag, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	for _, e := range entries {
		aliases, err := json.Marshal(e.Aliases)
		if err != nil {
			stmt.Close()
			return err
		}
		if e.DisplayName == "" {
			e.DisplayName = e.Name
		}
		if e.Source == "" {
			e.Source = "taxonomy"
		}
		if _, err := stmt.ExecContext(ctx, e.CanonicalID, e.Source, e.SourceID, e.Name, e.DisplayName, e.Description, e.Category, string(aliases), e.Lifecycle, e.Popularity, e.Tag, now); err != nil {
			stmt.Close()
			return err
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	meta := map[string]string{
		"tech_taxonomy_version":   version,
		"tech_taxonomy_synced_at": syncedAt,
	}
	for k, v := range counts {
		meta["tech_taxonomy_"+k] = fmt.Sprintf("%d", v)
	}
	for k, v := range meta {
		if _, err := conn.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

// UpsertTechTaxonomyEntry inserts or refreshes one model-created extension
// entry without touching the downloaded taxonomy snapshot.
func (s *Store) UpsertTechTaxonomyEntry(e TechTaxonomyEntry) error {
	aliases, err := json.Marshal(e.Aliases)
	if err != nil {
		return err
	}
	if e.DisplayName == "" {
		e.DisplayName = e.Name
	}
	if e.Source == "" {
		e.Source = "model-extension"
	}
	now := nowRFC3339()
	_, err = s.db.Exec(`INSERT INTO tech_taxonomy(canonical_id, source, source_id, name, display_name, description, category, aliases_json, lifecycle, popularity, tag, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(canonical_id) DO UPDATE SET source=excluded.source, source_id=excluded.source_id, name=excluded.name, display_name=excluded.display_name, description=excluded.description, category=excluded.category, aliases_json=excluded.aliases_json, lifecycle=excluded.lifecycle, popularity=excluded.popularity, tag=excluded.tag, updated_at=excluded.updated_at`,
		e.CanonicalID, e.Source, e.SourceID, e.Name, e.DisplayName, e.Description, e.Category, string(aliases), e.Lifecycle, e.Popularity, e.Tag, now)
	return err
}

// ListTechTaxonomy returns all candidates ordered deterministically.
func (s *Store) ListTechTaxonomy() ([]TechTaxonomyEntry, error) {
	rows, err := s.db.Query(`SELECT canonical_id, source, source_id, name, display_name, description, category, aliases_json, lifecycle, popularity, tag, updated_at FROM tech_taxonomy ORDER BY source, name, canonical_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TechTaxonomyEntry
	for rows.Next() {
		var e TechTaxonomyEntry
		var aliases string
		if err := rows.Scan(&e.CanonicalID, &e.Source, &e.SourceID, &e.Name, &e.DisplayName, &e.Description, &e.Category, &aliases, &e.Lifecycle, &e.Popularity, &e.Tag, &e.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(aliases), &e.Aliases)
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountTechTaxonomy returns the number of stored candidates.
func (s *Store) CountTechTaxonomy() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM tech_taxonomy`).Scan(&n)
	return n, err
}

// ListSessionTechTags returns tags for a session ordered by confidence then tag.
func (s *Store) ListSessionTechTags(sessionID int64) ([]SessionTechTag, error) {
	rows, err := s.db.Query(`SELECT session_id, canonical_id, name, tag, source, category, role, action, evidence_json, evidence_refs_json, confidence, updated_at FROM session_tech_tags WHERE session_id=? ORDER BY CASE role WHEN 'primary' THEN 0 ELSE 1 END, confidence DESC, tag ASC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionTechTag
	for rows.Next() {
		var t SessionTechTag
		var evidence, refs string
		if err := rows.Scan(&t.SessionID, &t.CanonicalID, &t.Name, &t.Tag, &t.Source, &t.Category, &t.Role, &t.Action, &evidence, &refs, &t.Confidence, &t.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(evidence), &t.Evidence)
		_ = json.Unmarshal([]byte(refs), &t.EvidenceRefs)
		if t.Role == "" {
			t.Role = "primary"
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ReplaceSessionTechTags atomically replaces a session's semantic tags.
func (s *Store) ReplaceSessionTechTags(sessionID int64, tags []SessionTechTag) error {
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
	if _, err := conn.ExecContext(ctx, `DELETE FROM session_tech_tags WHERE session_id=?`, sessionID); err != nil {
		return err
	}
	stmt, err := conn.PrepareContext(ctx, `INSERT INTO session_tech_tags(session_id, canonical_id, name, tag, source, category, role, action, evidence_json, evidence_refs_json, confidence, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	now := nowRFC3339()
	for _, t := range tags {
		ev, err := json.Marshal(t.Evidence)
		if err != nil {
			stmt.Close()
			return err
		}
		refs, err := json.Marshal(t.EvidenceRefs)
		if err != nil {
			stmt.Close()
			return err
		}
		role := t.Role
		if role == "" {
			role = "primary"
		}
		if _, err := stmt.ExecContext(ctx, sessionID, t.CanonicalID, t.Name, t.Tag, t.Source, t.Category, role, t.Action, string(ev), string(refs), t.Confidence, now); err != nil {
			stmt.Close()
			return err
		}
	}
	if err := stmt.Close(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

// GetSessionTagState returns the stored generation state for a session.
func (s *Store) GetSessionTagState(sessionID int64) (*SessionTagState, bool, error) {
	var st SessionTagState
	err := s.db.QueryRow(`SELECT session_id, source_hash, taxonomy_version, prompt_version, model, status, error, updated_at FROM session_tag_state WHERE session_id=?`, sessionID).
		Scan(&st.SessionID, &st.SourceHash, &st.TaxonomyVersion, &st.PromptVersion, &st.Model, &st.Status, &st.Error, &st.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &st, true, nil
}

// ListFailedSessionTagStates returns every session whose last tag generation
// attempt failed, ordered by session id.
func (s *Store) ListFailedSessionTagStates() ([]SessionTagState, error) {
	rows, err := s.db.Query(`SELECT session_id, source_hash, taxonomy_version, prompt_version, model, status, error, updated_at FROM session_tag_state WHERE status='error' ORDER BY session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionTagState
	for rows.Next() {
		var st SessionTagState
		if err := rows.Scan(&st.SessionID, &st.SourceHash, &st.TaxonomyVersion, &st.PromptVersion, &st.Model, &st.Status, &st.Error, &st.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// SetSessionTagState upserts generation state for a session.
func (s *Store) SetSessionTagState(st SessionTagState) error {
	_, err := s.db.Exec(`INSERT INTO session_tag_state(session_id, source_hash, taxonomy_version, prompt_version, model, status, error, updated_at) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET source_hash=excluded.source_hash, taxonomy_version=excluded.taxonomy_version, prompt_version=excluded.prompt_version, model=excluded.model, status=excluded.status, error=excluded.error, updated_at=excluded.updated_at`,
		st.SessionID, st.SourceHash, st.TaxonomyVersion, st.PromptVersion, st.Model, st.Status, st.Error, nowRFC3339())
	return err
}

// GetTagGenerationCache reads a cached chunk response.
func (s *Store) GetTagGenerationCache(key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT response_json FROM tag_generation_cache WHERE cache_key=?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// SetTagGenerationCache writes a validated chunk response.
func (s *Store) SetTagGenerationCache(key, response string) error {
	_, err := s.db.Exec(`INSERT INTO tag_generation_cache(cache_key, response_json, created_at) VALUES(?,?,?) ON CONFLICT(cache_key) DO UPDATE SET response_json=excluded.response_json, created_at=excluded.created_at`, strings.TrimSpace(key), response, nowRFC3339())
	return err
}

// TagStateMatches checks whether the stored state is current for the inputs.
func TagStateMatches(st *SessionTagState, sourceHash, taxonomyVersion, promptVersion, model string) bool {
	if st == nil {
		return false
	}
	return st.Status == "ok" && st.SourceHash == sourceHash && st.TaxonomyVersion == taxonomyVersion &&
		st.PromptVersion == promptVersion && st.Model == model
}
