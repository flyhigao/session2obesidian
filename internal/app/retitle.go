package app

import (
	"errors"
	"fmt"
	"strings"
)

// RetitleResult describes an explicit model retitle and re-render.
type RetitleResult struct {
	SessionID          int64  `json:"session_id"`
	Agent              string `json:"agent"`
	SourceID           string `json:"source_id"`
	OldTitle           string `json:"old_title"`
	NewTitle           string `json:"new_title"`
	RawPath            string `json:"raw_path"`
	Changed            bool   `json:"changed"`
	ProjectNotePath    string `json:"project_note_path,omitempty"`
	ProjectNoteChanged bool   `json:"project_note_changed,omitempty"`
}

// RetitleSession asks the configured title model to regenerate a session title
// from its full conversation, then re-renders the managed raw note in place.
// The raw path stays stable so existing links and anchors remain valid.
func (a *App) RetitleSession(key string) (*RetitleResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	if !a.Cfg.TitleModel.Enabled() {
		return nil, errors.New("title_model is not configured")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	sess, err := a.Store.ResolveSession(key)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sess.RawPath) == "" {
		return nil, fmt.Errorf("session %d has no raw note path; run a scan first", sess.ID)
	}
	if sess.Project == "" {
		return nil, fmt.Errorf("session %d has no project; run a scan first", sess.ID)
	}
	ref := sessionRefFromStore(sess)
	ps, err := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: true, Retitle: true})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(ps.Title) == "" {
		return nil, errors.New("retitle produced an empty title")
	}
	if len(ps.Messages) == 0 {
		return nil, fmt.Errorf("session %s/%s has no messages", sess.Agent, sess.SourceID)
	}
	if cerr := a.checkNoteWritable(sess.RawPath); cerr != nil {
		return nil, cerr
	}
	oldTitle := sess.Title
	a.initSessionOwnership(sess, &ps.Ref)
	outcome, err := a.renderAndWriteSession(sess, ps)
	if err != nil {
		return nil, err
	}
	if err := a.Store.SaveMessages(sess.ID, storeRoleMessages(ps)); err != nil {
		return nil, err
	}
	sess.Title = ps.Title
	sess.SourceHash = ps.SourceHash
	sess.NoteHash = outcome.ContentHash
	sess.RulesVersion = a.rulesVersion()
	sess.RulesHash = a.rulesHash()
	if err := a.Store.UpdateSession(sess); err != nil {
		return nil, err
	}
	res := &RetitleResult{
		SessionID: sess.ID,
		Agent:     sess.Agent,
		SourceID:  sess.SourceID,
		OldTitle:  oldTitle,
		NewTitle:  ps.Title,
		RawPath:   sess.RawPath,
		Changed:   outcome.Changed,
	}
	rel, changed, perr := a.RebuildProjectNote(sess.Project)
	if perr != nil {
		return res, perr
	}
	res.ProjectNotePath = rel
	res.ProjectNoteChanged = changed
	return res, nil
}
