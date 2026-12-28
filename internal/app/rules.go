package app

import (
	"errors"
	"time"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type RuleCheckItem struct {
	SessionID    int64  `json:"session_id"`
	Agent        string `json:"agent"`
	SourceID     string `json:"source_id"`
	RawPath      string `json:"raw_path"`
	OldVersion   string `json:"old_version,omitempty"`
	OldHash      string `json:"old_hash,omitempty"`
	RulesChanged bool   `json:"rules_changed"`
	Hit          bool   `json:"hit"`
	ChangedMsgs  int    `json:"changed_messages,omitempty"`
}

type RuleCheckReport struct {
	CurrentVersion string          `json:"current_version"`
	CurrentHash    string          `json:"current_hash"`
	RuleIDs        []string        `json:"rule_ids"`
	Scanned        int             `json:"scanned"`
	Changed        int             `json:"changed"`
	Hits           int             `json:"hits"`
	Retained       int             `json:"retained"`
	Items          []RuleCheckItem `json:"items,omitempty"`
	Issues         []string        `json:"issues,omitempty"`
}

// rulesChangeHits compares the redacted snapshot under the current rules with
// the stored redacted messages. It only reads local state and never calls a model.
func (a *App) rulesChangeHits(sess *store.Session, ps *PreparedSession) bool {
	if a.Store == nil || sess == nil || sess.ID == 0 || ps == nil {
		return false
	}
	stored, err := a.Store.ListMessages(sess.ID)
	if err != nil {
		return false
	}
	byID := map[string]store.Message{}
	for _, m := range stored {
		byID[m.MessageID] = m
	}
	if len(stored) != len(ps.Messages) {
		return true
	}
	for _, pm := range ps.Messages {
		sm, ok := byID[pm.ID]
		if !ok {
			return true
		}
		if sm.Digest != pm.Digest || sm.RedactedText != pm.RedactedText {
			return true
		}
	}
	return false
}

// CheckRules performs a read-only re-scan and reports which archived sessions
// would change under the currently configured rules. It never rewrites notes.
func (a *App) CheckRules() (*RuleCheckReport, error) {
	if a.Store == nil {
		return nil, errors.New("state database is not available")
	}
	rep := &RuleCheckReport{
		CurrentVersion: a.rulesVersion(),
		CurrentHash:    a.rulesHash(),
		RuleIDs:        a.rulesEngine().RuleIDs(),
	}
	sessions, err := a.Store.ListSessions()
	if err != nil {
		return nil, err
	}
	for i := range sessions {
		sess := sessions[i]
		if sess.Status != store.StatusArchived && sess.Status != store.StatusApprovedHistory {
			continue
		}
		rep.Scanned++
		if sess.RulesHash == rep.CurrentHash && sess.RulesHash != "" {
			continue
		}
		ref := sessionRefFromStored(&sess)
		exclude := 0
		if ref.SourceKind == model.KindFork {
			if g, gerr := a.Store.GetForkGrant(ref.Agent, ref.SourceID); gerr == nil {
				exclude = g.ExcludedCount
			}
		}
		ps, perr := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false, ExcludeMessages: exclude})
		if perr != nil {
			rep.Issues = append(rep.Issues, sess.Agent+"/"+sess.SourceID+": "+perr.Error())
			continue
		}
		item := RuleCheckItem{
			SessionID:    sess.ID,
			Agent:        sess.Agent,
			SourceID:     sess.SourceID,
			RawPath:      sess.RawPath,
			OldVersion:   sess.RulesVersion,
			OldHash:      sess.RulesHash,
			RulesChanged: true,
		}
		item.Hit = a.rulesChangeHits(&sess, ps)
		if item.Hit {
			item.ChangedMsgs = countChangedPrepared(&sess, ps, a)
		}
		rep.Changed++
		if item.Hit {
			rep.Hits++
			rep.Retained++
		}
		rep.Items = append(rep.Items, item)
	}
	return rep, nil
}

func sessionRefFromStored(s *store.Session) model.SessionRef {
	started, _ := time.Parse(time.RFC3339, s.StartedAt)
	kind := model.SessionKind(s.SourceKind)
	if kind == "" {
		kind = model.KindMain
	}
	return model.SessionRef{
		Agent:         s.Agent,
		SourceID:      s.SourceID,
		SourcePath:    s.SourcePath,
		SourceKind:    kind,
		Title:         s.Title,
		CreatedAt:     started,
		ParentSession: s.ParentSession,
	}
}

func countChangedPrepared(sess *store.Session, ps *PreparedSession, a *App) int {
	stored, err := a.Store.ListMessages(sess.ID)
	if err != nil {
		return 0
	}
	byID := map[string]store.Message{}
	for _, m := range stored {
		byID[m.MessageID] = m
	}
	n := 0
	for _, pm := range ps.Messages {
		sm, ok := byID[pm.ID]
		if !ok || sm.Digest != pm.Digest || sm.RedactedText != pm.RedactedText {
			n++
		}
	}
	return n
}

// unresolvedRuleHashes returns sessions retained under old rules that still
// need review before any automatic/manual Git publication.
func (a *App) unresolvedRuleHashes() ([]string, error) {
	if a.Store == nil {
		return nil, nil
	}
	sessions, err := a.Store.ListSessions()
	if err != nil {
		return nil, err
	}
	cur := a.rulesHash()
	var out []string
	for _, s := range sessions {
		if s.Status != store.StatusArchived && s.Status != store.StatusApprovedHistory {
			continue
		}
		if s.RulesHash != "" && s.RulesHash != cur {
			out = append(out, s.Agent+"/"+s.SourceID)
		}
	}
	return out, nil
}
