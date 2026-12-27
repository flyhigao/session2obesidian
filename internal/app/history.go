package app

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type PreviewMessage struct {
	Seq           int    `json:"seq"`
	ID            string `json:"id"`
	Role          string `json:"role"`
	Time          string `json:"time,omitempty"`
	Anchor        string `json:"anchor"`
	Text          string `json:"text"`
	Truncated     bool   `json:"truncated,omitempty"`
	Excluded      bool   `json:"excluded,omitempty"`
	AlwaysInclude bool   `json:"always_include,omitempty"`
}

type HistoryPreview struct {
	SessionID        int64             `json:"session_id"`
	Agent            string            `json:"agent"`
	SourceID         string            `json:"source_id"`
	SourcePath       string            `json:"source_path"`
	SourceKind       string            `json:"source_kind"`
	Project          string            `json:"project"`
	Title            string            `json:"title"`
	StartedAt        string            `json:"started_at"`
	Status           string            `json:"status"`
	SnapshotHash     string            `json:"snapshot_hash"`
	StoredSourceHash string            `json:"stored_source_hash,omitempty"`
	SourceChanged    bool              `json:"source_changed"`
	AlreadyApproved  bool              `json:"already_approved"`
	PreviewedAt      time.Time         `json:"previewed_at"`
	RedactionCounts  map[string]int    `json:"redaction_counts,omitempty"`
	Messages         []PreviewMessage  `json:"messages"`
	ExcludedCount    int               `json:"excluded_count"`
	Knowledge        []knowledge.Match `json:"knowledge,omitempty"`
	Notice           string            `json:"notice,omitempty"`
}

func truncateRunes(s string, max int) (string, bool) {
	r := []rune(s)
	if len(r) <= max {
		return s, false
	}
	return string(r[:max]) + "…", true
}

func sessionRefFromStore(sess *store.Session) model.SessionRef {
	ref := model.SessionRef{
		Agent:      sess.Agent,
		SourceID:   sess.SourceID,
		SourcePath: sess.SourcePath,
		SourceKind: model.SessionKind(sess.SourceKind),
		CreatedAt:  parseStoredTime(sess.StartedAt),
		Title:      sess.Title,
	}
	return ref
}

// HistoryPreview parses the live source, redacts it in memory and shows a
// bounded summary with snapshot hash. It performs no writes.
func (a *App) HistoryPreview(key string) (*HistoryPreview, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	sess, err := a.Store.ResolveSession(key)
	if err != nil {
		return nil, err
	}
	ref := sessionRefFromStore(sess)
	ps, err := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false})
	if err != nil {
		return nil, err
	}
	if len(ps.Messages) == 0 {
		return nil, fmt.Errorf("session %s/%s has no messages; import deferred until content arrives", sess.Agent, sess.SourceID)
	}
	msgs, overrides, decisions, err := a.effectiveMessagesFromPrepared(sess.ID, ps)
	if err != nil {
		return nil, err
	}
	excluded := map[string]bool{}
	for _, o := range overrides {
		if o.Action == "exclude" {
			excluded[o.MessageID] = true
		}
	}
	out := &HistoryPreview{
		SessionID:        sess.ID,
		Agent:            sess.Agent,
		SourceID:         sess.SourceID,
		SourcePath:       sess.SourcePath,
		SourceKind:       sess.SourceKind,
		Project:          sess.Project,
		Title:            ps.Title,
		StartedAt:        sess.StartedAt,
		Status:           sess.Status,
		SnapshotHash:     ps.SourceHash,
		StoredSourceHash: sess.SourceHash,
		SourceChanged:    sess.SourceHash != "" && sess.SourceHash != ps.SourceHash,
		PreviewedAt:      time.Now().UTC(),
		RedactionCounts:  ps.RedactionCounts,
		Knowledge:        a.matchesFor(sess.ID, msgs, decisions),
	}
	if sess.Status == store.StatusApprovedHistory {
		has, err := a.Store.HasApproval(sess.ID, ps.SourceHash)
		if err != nil {
			return nil, err
		}
		out.AlreadyApproved = has
	}
	for i, m := range ps.Messages {
		text, truncated := truncateRunes(strings.TrimSpace(m.RedactedText), 160)
		anchor := m.Anchor
		if anchor == "" {
			anchor = render.MessageAnchor(m.ID)
		}
		pm := PreviewMessage{
			Seq:       i + 1,
			ID:        m.ID,
			Role:      m.Role,
			Time:      formatMessageTime(m.Time),
			Anchor:    anchor,
			Text:      text,
			Truncated: truncated,
		}
		if m.Role == "user" {
			pm.AlwaysInclude = true
		} else if excluded[m.ID] {
			pm.Excluded = true
			out.ExcludedCount++
		}
		out.Messages = append(out.Messages, pm)
	}
	if sess.Status == store.StatusPendingHistory {
		out.Notice = "会话尚未归档（可能因写入冲突）；修复后执行 s2o scan 会自动重试归档"
	}
	return out, nil
}

type ApproveResult struct {
	SessionID          int64    `json:"session_id"`
	Agent              string   `json:"agent"`
	SourceID           string   `json:"source_id"`
	RawPath            string   `json:"raw_path"`
	SnapshotHash       string   `json:"snapshot_hash"`
	Title              string   `json:"title"`
	MessageCount       int      `json:"message_count"`
	ExcludedCount      int      `json:"excluded_count"`
	Concepts           []string `json:"concepts,omitempty"`
	AlreadyApproved    bool     `json:"already_approved,omitempty"`
	Changed            bool     `json:"changed"`
	ProjectNotePath    string   `json:"project_note_path,omitempty"`
	ProjectNoteChanged bool     `json:"project_note_changed,omitempty"`
	ProjectNoteError   string   `json:"project_note_error,omitempty"`
}

// HistoryApprove binds the current live snapshot hash to an approval and
// writes/updates the managed raw note for a historical session.
func (a *App) HistoryApprove(key string) (*ApproveResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	sess, err := a.Store.ResolveSession(key)
	if err != nil {
		return nil, err
	}
	if sess.Project == "" {
		return nil, fmt.Errorf("session %s has no matching configured project; add a project mapping and rescan before approval", sess.SourceID)
	}
	project, ok := a.projectByName(sess.Project)
	if !ok {
		return nil, fmt.Errorf("session project %q is not configured", sess.Project)
	}
	ref := sessionRefFromStore(sess)
	ps, err := a.Prepare(ref)
	if err != nil {
		return nil, err
	}
	if len(ps.Messages) == 0 {
		return nil, fmt.Errorf("session %s/%s has no messages; import deferred until content arrives", sess.Agent, sess.SourceID)
	}
	if sess.RawPath == "" {
		sess.RawPath = a.rawPathFor(ps)
	}
	if sess.StartedAt == "" {
		sess.StartedAt = formatSessionTime(preparedStart(ps))
	}
	msgs, _, decisions, err := a.effectiveMessagesFromPrepared(sess.ID, ps)
	if err != nil {
		return nil, err
	}
	matches := a.matchesFor(sess.ID, msgs, decisions)
	if sess.Status == store.StatusApprovedHistory && sess.SourceHash == ps.SourceHash {
		has, err := a.Store.HasApproval(sess.ID, ps.SourceHash)
		if err != nil {
			return nil, err
		}
		if has {
			if cerr := a.checkNoteWritable(sess.RawPath); cerr == nil {
				out := &ApproveResult{
					SessionID:       sess.ID,
					Agent:           sess.Agent,
					SourceID:        sess.SourceID,
					RawPath:         sess.RawPath,
					SnapshotHash:    ps.SourceHash,
					Title:           ps.Title,
					MessageCount:    len(msgs),
					AlreadyApproved: true,
					Changed:         false,
				}
				for _, m := range matches {
					out.Concepts = append(out.Concepts, m.Concept.ID)
				}
				return out, nil
			}
		}
	}
	// Ensure project name is set on session before rendering.
	sess.Project = project.Name
	outcome, err := a.renderAndWriteSession(sess, ps)
	if err != nil {
		return nil, err
	}
	includedIDs := make([]string, 0, len(msgs))
	for _, m := range msgs {
		includedIDs = append(includedIDs, m.ID)
	}
	if err := a.Store.SaveMessages(sess.ID, storeRoleMessages(ps)); err != nil {
		return nil, err
	}
	if err := a.Store.RecordApproval(sess.ID, ps.SourceHash, includedIDs); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	sess.Status = store.StatusApprovedHistory
	sess.SourceHash = ps.SourceHash
	sess.NoteHash = outcome.ContentHash
	sess.ApprovedAt = now
	sess.Title = ps.Title
	if err := a.Store.UpdateSession(sess); err != nil {
		return nil, err
	}
	res := &ApproveResult{
		SessionID:    sess.ID,
		Agent:        sess.Agent,
		SourceID:     sess.SourceID,
		RawPath:      sess.RawPath,
		SnapshotHash: ps.SourceHash,
		Title:        ps.Title,
		MessageCount: len(msgs),
		Changed:      outcome.Changed,
	}
	excluded := 0
	for _, m := range ps.Messages {
		if m.Role == "user" {
			continue
		}
		if excludedMapHas(a, sess.ID, m.ID) {
			excluded++
		}
	}
	res.ExcludedCount = excluded
	for _, m := range matches {
		res.Concepts = append(res.Concepts, m.Concept.ID)
	}
	rel, changed, perr := a.RebuildProjectNote(project.Name)
	res.ProjectNotePath = rel
	res.ProjectNoteChanged = changed
	if perr != nil {
		res.ProjectNoteError = perr.Error()
	}
	return res, nil
}

func excludedMapHas(a *App, sessionID int64, messageID string) bool {
	ovs, err := a.Store.ListMessageOverrides(sessionID)
	if err != nil {
		return false
	}
	for _, o := range ovs {
		if o.MessageID == messageID && o.Action == "exclude" {
			return true
		}
	}
	return false
}
