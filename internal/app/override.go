package app

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type OverrideResult struct {
	SessionID          int64  `json:"session_id"`
	Agent              string `json:"agent"`
	SourceID           string `json:"source_id"`
	Kind               string `json:"kind"` // message | concept
	Target             string `json:"target"`
	Action             string `json:"action"`
	Reason             string `json:"reason,omitempty"`
	Status             string `json:"status"`
	NoteUpdated        bool   `json:"note_updated"`
	RawPath            string `json:"raw_path,omitempty"`
	ProjectNotePath    string `json:"project_note_path,omitempty"`
	ProjectNoteChanged bool   `json:"project_note_changed,omitempty"`
	ProjectNoteError   string `json:"project_note_error,omitempty"`
}

func resolveMessageKey(msgs []store.Message, key string) (*store.Message, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("message id or sequence number is required")
	}
	for i := range msgs {
		if msgs[i].MessageID == key {
			return &msgs[i], nil
		}
	}
	if n, err := strconv.Atoi(key); err == nil {
		for i := range msgs {
			if msgs[i].Seq == n {
				return &msgs[i], nil
			}
		}
	}
	// Unique prefix fallback.
	var match *store.Message
	for i := range msgs {
		if strings.HasPrefix(msgs[i].MessageID, key) {
			if match != nil {
				return nil, fmt.Errorf("message key %q is ambiguous", key)
			}
			match = &msgs[i]
		}
	}
	if match != nil {
		return match, nil
	}
	return nil, fmt.Errorf("message %q not found in session snapshot", key)
}

func normalizeAction(action string) (string, error) {
	a := strings.ToLower(strings.TrimSpace(action))
	if a == "" {
		a = "exclude"
	}
	switch a {
	case "exclude", "include", "clear":
		return a, nil
	default:
		return "", fmt.Errorf("invalid action %q (want exclude, include or clear)", action)
	}
}

// OverrideMessage stores a persistent human correction for one message and
// re-renders an already managed note when applicable.
func (a *App) OverrideMessage(sessionKey, messageKey, action, reason string) (*OverrideResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	act, err := normalizeAction(action)
	if err != nil {
		return nil, err
	}
	sess, err := a.Store.ResolveSession(sessionKey)
	if err != nil {
		return nil, err
	}
	msgs, err := a.Store.ListMessages(sess.ID)
	if err != nil {
		return nil, err
	}
	m, err := resolveMessageKey(msgs, messageKey)
	if err != nil {
		return nil, err
	}
	if m.Role == "user" && act == "exclude" {
		return nil, errors.New("user messages cannot be excluded")
	}
	if act == "clear" {
		err = a.Store.DeleteMessageOverride(sess.ID, m.MessageID)
	} else {
		err = a.Store.SetMessageOverride(sess.ID, m.MessageID, act, reason)
	}
	if err != nil {
		return nil, err
	}
	res := &OverrideResult{
		SessionID: sess.ID,
		Agent:     sess.Agent,
		SourceID:  sess.SourceID,
		Kind:      "message",
		Target:    m.MessageID,
		Action:    act,
		Reason:    reason,
		Status:    sess.Status,
	}
	if sess.Status == store.StatusArchived || sess.Status == store.StatusApprovedHistory {
		ref := sessionRefFromStore(sess)
		ps, err := a.Prepare(ref)
		if err != nil {
			return res, err
		}
		if ps.SourceHash != sess.SourceHash {
			return res, fmt.Errorf("source changed since last scan (snapshot %s != stored %s); run `s2o scan` first", shortHash(ps.SourceHash), shortHash(sess.SourceHash))
		}
		outcome, err := a.renderAndWriteSession(sess, ps)
		if err != nil {
			return res, err
		}
		sess.NoteHash = outcome.ContentHash
		if err := a.Store.UpdateSession(sess); err != nil {
			return res, err
		}
		res.NoteUpdated = outcome.Changed
		res.RawPath = sess.RawPath
		rel, changed, perr := a.RebuildProjectNote(sess.Project)
		res.ProjectNotePath = rel
		res.ProjectNoteChanged = changed
		if perr != nil {
			res.ProjectNoteError = perr.Error()
		}
	}
	return res, nil
}

func shortHash(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func findConcept(v *knowledge.Vocab, key string) (*knowledge.Concept, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("concept id is required")
	}
	for i := range v.Concepts {
		if v.Concepts[i].ID == key {
			return &v.Concepts[i], nil
		}
	}
	for i := range v.Concepts {
		if strings.EqualFold(v.Concepts[i].Name, key) {
			return &v.Concepts[i], nil
		}
	}
	return nil, fmt.Errorf("concept %q not found in vocabulary", key)
}

// OverrideConcept stores a persistent include/exclude decision for one concept.
func (a *App) OverrideConcept(sessionKey, conceptKey, action, reason string) (*OverrideResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	act, err := normalizeAction(action)
	if err != nil {
		return nil, err
	}
	sess, err := a.Store.ResolveSession(sessionKey)
	if err != nil {
		return nil, err
	}
	concept, err := findConcept(a.Vocab, conceptKey)
	if err != nil {
		return nil, err
	}
	if act == "clear" {
		err = a.Store.DeleteConceptDecision(sess.ID, concept.ID)
	} else {
		err = a.Store.SetConceptDecision(sess.ID, concept.ID, act, reason)
	}
	if err != nil {
		return nil, err
	}
	res := &OverrideResult{
		SessionID: sess.ID,
		Agent:     sess.Agent,
		SourceID:  sess.SourceID,
		Kind:      "concept",
		Target:    concept.ID,
		Action:    act,
		Reason:    reason,
		Status:    sess.Status,
	}
	if sess.Status == store.StatusArchived || sess.Status == store.StatusApprovedHistory {
		ref := sessionRefFromStore(sess)
		ps, err := a.Prepare(ref)
		if err != nil {
			return res, err
		}
		if ps.SourceHash != sess.SourceHash {
			return res, fmt.Errorf("source changed since last scan (snapshot %s != stored %s); run `s2o scan` first", shortHash(ps.SourceHash), shortHash(sess.SourceHash))
		}
		outcome, err := a.renderAndWriteSession(sess, ps)
		if err != nil {
			return res, err
		}
		sess.NoteHash = outcome.ContentHash
		if err := a.Store.UpdateSession(sess); err != nil {
			return res, err
		}
		res.NoteUpdated = outcome.Changed
		res.RawPath = sess.RawPath
		rel, changed, perr := a.RebuildProjectNote(sess.Project)
		res.ProjectNotePath = rel
		res.ProjectNoteChanged = changed
		if perr != nil {
			res.ProjectNoteError = perr.Error()
		}
	}
	return res, nil
}
