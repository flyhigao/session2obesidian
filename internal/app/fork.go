package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type ForkListEntry struct {
	Agent         string `json:"agent"`
	SourceID      string `json:"source_id"`
	SourcePath    string `json:"source_path,omitempty"`
	ParentSession string `json:"parent_session,omitempty"`
	Granted       bool   `json:"granted"`
	ExcludedCount int    `json:"excluded_count,omitempty"`
	PrefixMatches bool   `json:"prefix_matches,omitempty"`
	ParentReady   bool   `json:"parent_ready,omitempty"`
	Reason        string `json:"reason,omitempty"`
	ConfirmedAt   string `json:"confirmed_at,omitempty"`
	Issue         string `json:"issue,omitempty"`
}

type ForkGrantResult struct {
	Grant         *store.ForkGrant `json:"grant"`
	TotalMessages int              `json:"total_messages"`
	KeptMessages  int              `json:"kept_messages"`
	ParentNote    string           `json:"parent_note,omitempty"`
}

func forkPrefixDigest(ps *PreparedSession, n int) string {
	h := sha256.New()
	for i := 0; i < n && i < len(ps.Messages); i++ {
		hashField(h, ps.Messages[i].ID)
		hashField(h, ps.Messages[i].Digest)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (a *App) resolveSourceRef(key string) (model.SessionRef, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return model.SessionRef{}, errors.New("session key is empty")
	}
	inv := a.inventory(nil)
	var refs []model.SessionRef
	for _, r := range inv.All() {
		if r.SourceKind == model.KindFork {
			refs = append(refs, r)
		}
	}
	// Exact agent:source_id match first.
	for _, r := range refs {
		if r.Agent+":"+r.SourceID == key {
			return r, nil
		}
	}
	var exact, prefix []model.SessionRef
	for _, r := range refs {
		if r.SourceID == key {
			exact = append(exact, r)
		} else if strings.HasPrefix(r.SourceID, key) {
			prefix = append(prefix, r)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		return model.SessionRef{}, fmt.Errorf("source key %q is ambiguous across agents; use agent:source_id", key)
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	if len(prefix) > 1 {
		return model.SessionRef{}, fmt.Errorf("source key %q matches %d forks; use a longer key", key, len(prefix))
	}
	// An already indexed fork can be re-granted while source inventory is unavailable.
	if a.Store != nil {
		if sess, err := a.Store.ResolveSession(key); err == nil {
			return sessionRefFromStored(sess), nil
		}
	}
	return model.SessionRef{}, fmt.Errorf("fork source %q not found in source inventory", key)
}

func (a *App) forkParentForGrant(g *store.ForkGrant) (*store.Session, string, error) {
	if g == nil || strings.TrimSpace(g.ParentSession) == "" {
		return nil, "", errors.New("fork grant has no parent session")
	}
	parentAgent, parentSource := splitSessionParent(g.ParentSession, g.Agent)
	parent, err := a.Store.GetSessionBySource(parentAgent, parentSource)
	if err != nil {
		return nil, "", fmt.Errorf("parent session %s/%s is not archived in the index", parentAgent, parentSource)
	}
	if parent.Status != store.StatusArchived && parent.Status != store.StatusApprovedHistory {
		return nil, "", fmt.Errorf("parent session %s/%s status is %s, not archived", parentAgent, parentSource, parent.Status)
	}
	if parent.RawPath == "" {
		return nil, "", fmt.Errorf("parent session %s/%s has no archived note", parentAgent, parentSource)
	}
	all, err := a.Store.ListSessions()
	if err != nil {
		return nil, "", err
	}
	for _, s := range all {
		if s.ID != parent.ID && s.RawPath == parent.RawPath {
			return nil, "", fmt.Errorf("parent note %s is shared by multiple sessions; parent identity is not unique", parent.RawPath)
		}
	}
	block, exists, err := a.noteBlock(parent.RawPath)
	if err != nil {
		return nil, "", fmt.Errorf("parent note %s: %w", parent.RawPath, err)
	}
	if !exists || block == nil {
		return nil, "", fmt.Errorf("parent note %s does not exist", parent.RawPath)
	}
	if err := a.managementMatchesSession(parent, block); err != nil {
		return nil, "", fmt.Errorf("parent note identity mismatch: %w", err)
	}
	if block.Agent != parent.Agent || block.SourceID != parent.SourceID || block.SourceKind != string(model.KindMain) {
		return nil, "", fmt.Errorf("parent note is not an archived main session note")
	}
	spec := parentSource
	if parentAgent != g.Agent {
		spec = parentAgent + ":" + parentSource
	}
	return parent, spec, nil
}

// ListForks reports fork sources from the read-only inventory together with
// local grants (a grant never comes from note metadata).
func (a *App) ListForks() ([]ForkListEntry, error) {
	grants := map[string]store.ForkGrant{}
	if a.Store != nil {
		list, err := a.Store.ListForkGrants()
		if err != nil {
			return nil, err
		}
		for _, g := range list {
			grants[sourceKey(g.Agent, g.SourceID)] = g
		}
	}
	inv := a.inventory(nil)
	seen := map[string]bool{}
	var out []ForkListEntry
	for _, ref := range inv.All() {
		if ref.SourceKind != model.KindFork {
			continue
		}
		k := sourceKey(ref.Agent, ref.SourceID)
		if seen[k] {
			continue
		}
		seen[k] = true
		e := ForkListEntry{Agent: ref.Agent, SourceID: ref.SourceID, SourcePath: ref.SourcePath, ParentSession: ref.ParentSession}
		if g, ok := grants[k]; ok {
			e.Granted = true
			e.ExcludedCount = g.ExcludedCount
			e.Reason = g.Reason
			e.ConfirmedAt = g.ConfirmedAt
			e.ParentSession = g.ParentSession
			if _, _, perr := a.forkParentForGrant(&g); perr != nil {
				e.Issue = perr.Error()
			} else {
				e.ParentReady = true
			}
			full, err := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false})
			if err != nil {
				e.Issue = "prepare fork: " + err.Error()
			} else if g.ExcludedCount < 0 || g.ExcludedCount > len(full.Messages) {
				e.Issue = fmt.Sprintf("grant excludes %d messages but source has %d", g.ExcludedCount, len(full.Messages))
			} else {
				e.PrefixMatches = forkPrefixDigest(full, g.ExcludedCount) == g.PrefixDigest
				if !e.PrefixMatches {
					e.Issue = "inherited prefix changed since grant; revoke and re-grant after review"
				}
			}
		}
		out = append(out, e)
	}
	for k, g := range grants {
		if seen[k] {
			continue
		}
		parentReady := false
		issue := "source not present in current inventory"
		if _, _, err := a.forkParentForGrant(&g); err == nil {
			parentReady = true
		} else {
			issue = err.Error()
		}
		out = append(out, ForkListEntry{Agent: g.Agent, SourceID: g.SourceID, ParentSession: g.ParentSession, Granted: true, ExcludedCount: g.ExcludedCount, Reason: g.Reason, ConfirmedAt: g.ConfirmedAt, ParentReady: parentReady, Issue: issue})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Agent != out[j].Agent {
			return out[i].Agent < out[j].Agent
		}
		return out[i].SourceID < out[j].SourceID
	})
	return out, nil
}

// GrantFork records explicit authorization for one fork source. The inherited
// prefix must be identified by count and is pinned by a digest of message IDs
// and redacted digests; it is never copied into the grant or archive.
func (a *App) GrantFork(sessionKey, parentKey string, exclude int, reason string) (*ForkGrantResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database is not available")
	}
	if exclude < 0 {
		return nil, errors.New("exclude count must be >= 0")
	}
	if strings.TrimSpace(reason) == "" {
		return nil, errors.New("fork grant requires --reason")
	}
	ref, err := a.resolveSourceRef(sessionKey)
	if err != nil {
		return nil, err
	}
	if ref.SourceKind != model.KindFork {
		return nil, fmt.Errorf("source %s/%s is %s, only fork sources can be granted", ref.Agent, ref.SourceID, ref.SourceKind)
	}
	full, err := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false})
	if err != nil {
		return nil, err
	}
	if exclude >= len(full.Messages) {
		return nil, fmt.Errorf("exclude count %d leaves no independent messages (source has %d)", exclude, len(full.Messages))
	}
	parentSpec := strings.TrimSpace(parentKey)
	if parentSpec == "" {
		parentSpec = strings.TrimSpace(ref.ParentSession)
		if parentSpec == "" {
			return nil, errors.New("fork source has no parent metadata; pass --parent <session>")
		}
	} else if a.Store != nil {
		if parent, err := a.Store.ResolveSession(parentSpec); err == nil {
			parentSpec = parent.SourceID
			if parent.Agent != ref.Agent {
				parentSpec = parent.Agent + ":" + parent.SourceID
			}
		}
	}
	g := &store.ForkGrant{
		Agent:         ref.Agent,
		SourceID:      ref.SourceID,
		ParentSession: parentSpec,
		ExcludedCount: exclude,
		PrefixDigest:  forkPrefixDigest(full, exclude),
		Reason:        strings.TrimSpace(reason),
	}
	parent, spec, err := a.forkParentForGrant(g)
	if err != nil {
		return nil, fmt.Errorf("parent check: %w", err)
	}
	g.ParentSession = spec
	if err := a.Store.SetForkGrant(g); err != nil {
		return nil, err
	}
	return &ForkGrantResult{Grant: g, TotalMessages: len(full.Messages), KeptMessages: len(full.Messages) - exclude, ParentNote: parent.RawPath}, nil
}

// RevokeFork removes a local fork grant. It never touches notes or index rows.
func (a *App) RevokeFork(sessionKey string) (agent, sourceID string, err error) {
	if a.Store == nil {
		return "", "", errors.New("state database is not available")
	}
	agent, sourceID, err = resolveAgentSourceKey(sessionKey)
	if err != nil {
		ref, rerr := a.resolveSourceRef(sessionKey)
		if rerr != nil {
			return "", "", err
		}
		agent, sourceID = ref.Agent, ref.SourceID
	}
	ok, err := a.Store.DeleteForkGrant(agent, sourceID)
	if err != nil {
		return "", "", err
	}
	if !ok {
		return "", "", fmt.Errorf("no fork grant for %s/%s", agent, sourceID)
	}
	return agent, sourceID, nil
}

func resolveAgentSourceKey(key string) (string, string, error) {
	key = strings.TrimSpace(key)
	if i := strings.IndexByte(key, ':'); i > 0 && i < len(key)-1 {
		return strings.ToLower(key[:i]), key[i+1:], nil
	}
	return "", "", errors.New("session key must be agent:source_id")
}

// forkGrantForScan validates a grant against the current source and parent.
func (a *App) forkGrantForScan(ref model.SessionRef) (*store.ForkGrant, error) {
	if a.Store == nil {
		return nil, errors.New("state database is not available")
	}
	g, err := a.Store.GetForkGrant(ref.Agent, ref.SourceID)
	if err != nil {
		return nil, err
	}
	if g.ExcludedCount < 0 {
		return nil, errors.New("fork grant has negative exclude count")
	}
	if _, _, err := a.forkParentForGrant(g); err != nil {
		return nil, fmt.Errorf("parent not ready: %w", err)
	}
	full, err := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false})
	if err != nil {
		return nil, err
	}
	if g.ExcludedCount >= len(full.Messages) {
		return nil, fmt.Errorf("fork grant excludes %d of %d messages", g.ExcludedCount, len(full.Messages))
	}
	if forkPrefixDigest(full, g.ExcludedCount) != g.PrefixDigest {
		return nil, errors.New("inherited prefix changed since grant; revoke and re-grant after review")
	}
	return g, nil
}
