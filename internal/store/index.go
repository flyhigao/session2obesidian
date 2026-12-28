package store

import "fmt"

// RebuiltSession is one session reconstructed from a v2 management block.
type RebuiltSession struct {
	Session   Session
	Messages  []Message
	Overrides []Override
	Decisions []ConceptDecision
}

// RebuiltManaged is one managed file entry reconstructed during rebuild.
type RebuiltManaged struct {
	Path      string
	Kind      string
	SessionID int64
	Hash      string
}

// ReplaceDerivedIndex atomically replaces everything that can be derived from
// managed notes. Local-only tables (meta, blacklist, activity, git_transactions,
// fork_grants, ownership_transfers) are intentionally preserved; approvals and
// derived message/concept overrides are cleared and restored from notes.
func (s *Store) ReplaceDerivedIndex(items []RebuiltSession, managed []RebuiltManaged) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Preserve existing manual approvals only when the rebuilt session identity
	// and source snapshot hash still match. Rebuild never fabricates grants from
	// note metadata.
	type savedApproval struct {
		Agent, SourceID, SourceHash, ApprovedAt string
		Messages                                []string
	}
	var approvals []savedApproval
	rows, err := tx.Query(`SELECT s.agent, s.source_id, a.source_hash, a.approved_at, a.id
		FROM approvals a JOIN sessions s ON s.id = a.session_id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var ap savedApproval
		var aid int64
		if err := rows.Scan(&ap.Agent, &ap.SourceID, &ap.SourceHash, &ap.ApprovedAt, &aid); err != nil {
			rows.Close()
			return err
		}
		approvals = append(approvals, ap)
		// Remember approval id separately below via parallel slice.
		approvals[len(approvals)-1].Messages = append(approvals[len(approvals)-1].Messages, fmt.Sprintf("#%d", aid))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	// Fetch approval message ids keyed by approval id, then attach them.
	for i := range approvals {
		var aid int64
		fmt.Sscanf(approvals[i].Messages[0], "#%d", &aid)
		approvals[i].Messages = nil
		mr, err := tx.Query(`SELECT message_id FROM approval_messages WHERE approval_id=? ORDER BY message_id`, aid)
		if err != nil {
			return err
		}
		for mr.Next() {
			var mid string
			if err := mr.Scan(&mid); err != nil {
				mr.Close()
				return err
			}
			approvals[i].Messages = append(approvals[i].Messages, mid)
		}
		mr.Close()
	}
	for _, q := range []string{
		`DELETE FROM approvals`,
		`DELETE FROM approval_messages`,
		`DELETE FROM overrides`,
		`DELETE FROM concept_decisions`,
		`DELETE FROM message_anchors`,
		`DELETE FROM messages`,
		`DELETE FROM managed_files`,
		`DELETE FROM sessions`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("rebuild clear: %w", err)
		}
	}
	sessionIDMap := map[int64]int64{}
	for _, it := range items {
		x := it.Session
		now := nowRFC3339()
		if x.CreatedAt == "" {
			x.CreatedAt = now
		}
		x.UpdatedAt = now
		if x.OriginDeviceID == "" {
			x.OriginDeviceID = x.OwnerDeviceID
		}
		if x.OwnerEpoch <= 0 {
			x.OwnerEpoch = 1
		}
		res, err := tx.Exec(`INSERT INTO sessions(agent, source_id, source_path, source_kind, project, title, started_at, raw_path, status, source_hash, note_hash, baseline_at, approved_at, created_at, updated_at, origin_device_id, owner_device_id, owner_install_id, owner_epoch, timezone, parent_session, rules_version, rules_hash)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			x.Agent, x.SourceID, x.SourcePath, x.SourceKind, x.Project, x.Title, x.StartedAt, x.RawPath, x.Status, x.SourceHash, x.NoteHash, x.BaselineAt, x.ApprovedAt, x.CreatedAt, x.UpdatedAt, x.OriginDeviceID, x.OwnerDeviceID, x.OwnerInstallID, x.OwnerEpoch, x.Timezone, x.ParentSession, x.RulesVersion, x.RulesHash)
		if err != nil {
			return fmt.Errorf("rebuild insert session %s/%s: %w", x.Agent, x.SourceID, err)
		}
		newID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if it.Session.ID != 0 {
			sessionIDMap[it.Session.ID] = newID
		}
		for _, m := range it.Messages {
			if _, err := tx.Exec(`INSERT INTO messages(session_id, message_id, seq, role, time, redacted_text, digest, anchor) VALUES(?,?,?,?,?,?,?,?)`,
				newID, m.MessageID, m.Seq, m.Role, m.Time, m.RedactedText, m.Digest, m.Anchor); err != nil {
				return fmt.Errorf("rebuild insert message %s: %w", m.MessageID, err)
			}
			if m.Anchor != "" {
				if _, err := tx.Exec(`INSERT INTO message_anchors(session_id, message_id, anchor) VALUES(?,?,?)
					ON CONFLICT(session_id, message_id) DO NOTHING`, newID, m.MessageID, m.Anchor); err != nil {
					return fmt.Errorf("rebuild anchor %s: %w", m.MessageID, err)
				}
			}
		}
		for _, o := range it.Overrides {
			if _, err := tx.Exec(`INSERT INTO overrides(session_id, message_id, action, reason, created_at) VALUES(?,?,?,?,?)
				ON CONFLICT(session_id, message_id) DO UPDATE SET action=excluded.action, reason=excluded.reason, created_at=excluded.created_at`,
				newID, o.MessageID, o.Action, o.Reason, now); err != nil {
				return fmt.Errorf("rebuild override %s: %w", o.MessageID, err)
			}
		}
		for _, d := range it.Decisions {
			if _, err := tx.Exec(`INSERT INTO concept_decisions(session_id, concept_id, action, reason, created_at) VALUES(?,?,?,?,?)
				ON CONFLICT(session_id, concept_id) DO UPDATE SET action=excluded.action, reason=excluded.reason, created_at=excluded.created_at`,
				newID, d.ConceptID, d.Action, d.Reason, now); err != nil {
				return fmt.Errorf("rebuild concept decision %s: %w", d.ConceptID, err)
			}
		}
	}
	newByKey := map[string]int64{}
	newHash := map[string]string{}
	for _, it := range items {
		key := it.Session.Agent + "\x00" + it.Session.SourceID
		if sid, ok := sessionIDMap[it.Session.ID]; ok {
			newByKey[key] = sid
		}
		newHash[key] = it.Session.SourceHash
	}
	for _, ap := range approvals {
		key := ap.Agent + "\x00" + ap.SourceID
		sid, ok := newByKey[key]
		if !ok || ap.SourceHash == "" || newHash[key] != ap.SourceHash {
			continue
		}
		res, err := tx.Exec(`INSERT INTO approvals(session_id, source_hash, approved_at) VALUES(?,?,?)
			ON CONFLICT(session_id, source_hash) DO UPDATE SET approved_at=excluded.approved_at`, sid, ap.SourceHash, ap.ApprovedAt)
		if err != nil {
			return err
		}
		aid, _ := res.LastInsertId()
		if aid == 0 {
			if err := tx.QueryRow(`SELECT id FROM approvals WHERE session_id=? AND source_hash=?`, sid, ap.SourceHash).Scan(&aid); err != nil {
				return err
			}
		}
		for _, mid := range ap.Messages {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO approval_messages(approval_id, message_id) VALUES(?,?)`, aid, mid); err != nil {
				return err
			}
		}
	}
	for _, m := range managed {
		sid := m.SessionID
		if mapped, ok := sessionIDMap[sid]; ok {
			sid = mapped
		}
		if _, err := tx.Exec(`INSERT INTO managed_files(path, kind, session_id, content_hash, updated_at) VALUES(?,?,?,?,?)
			ON CONFLICT(path) DO UPDATE SET kind=excluded.kind, session_id=excluded.session_id, content_hash=excluded.content_hash, updated_at=excluded.updated_at`,
			m.Path, m.Kind, sid, m.Hash, nowRFC3339()); err != nil {
			return fmt.Errorf("rebuild managed file %s: %w", m.Path, err)
		}
	}
	return tx.Commit()
}
