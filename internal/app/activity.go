package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/source"
	"github.com/flyhigao/session2obesidian/internal/store"
)

// activityFingerprint identifies the parsed message snapshot independent of
// mutable fields such as the generated title or allocated vault path.
type activityFingerprint struct {
	Hash      string
	IDs       []string
	IDsJSON   string
	Count     int
	LastEvent time.Time
}

func preparedActivityFingerprint(ps *PreparedSession) activityFingerprint {
	h := sha256.New()
	ids := make([]string, 0, len(ps.Messages))
	seen := map[string]bool{}
	var last time.Time
	for i, m := range ps.Messages {
		hashField(h, "activity-v1")
		hashField(h, strings.TrimSpace(m.ID))
		hashField(h, strings.TrimSpace(m.Role))
		mt := ""
		if !m.Time.IsZero() {
			mt = m.Time.UTC().Format(time.RFC3339Nano)
			if m.Time.After(last) {
				last = m.Time
			}
		}
		hashField(h, mt)
		hashField(h, m.RedactedText)
		if m.ID != "" && !seen[m.ID] {
			seen[m.ID] = true
			ids = append(ids, m.ID)
		}
		_ = i
	}
	sort.Strings(ids)
	if ids == nil {
		ids = []string{}
	}
	b, _ := json.Marshal(ids)
	return activityFingerprint{
		Hash:      hex.EncodeToString(h.Sum(nil)),
		IDs:       ids,
		IDsJSON:   string(b),
		Count:     len(ps.Messages),
		LastEvent: last.UTC(),
	}
}

func parseActivityTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err == nil {
		return t.UTC()
	}
	t, _ = time.Parse(time.RFC3339, s)
	return t.UTC()
}

func formatActivityTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func decodeActivityIDs(s string) []string {
	var ids []string
	if err := json.Unmarshal([]byte(s), &ids); err != nil {
		return nil
	}
	return ids
}

func messagesLost(prevIDsJSON string, current []string) bool {
	prev := decodeActivityIDs(prevIDsJSON)
	if len(prev) == 0 {
		return false
	}
	cur := make(map[string]bool, len(current))
	for _, id := range current {
		cur[id] = true
	}
	for _, id := range prev {
		if !cur[id] {
			return true
		}
	}
	return false
}

// ActivityDecision is the result of evaluating a session's observation state.
type ActivityDecision struct {
	Ready         bool
	Closed        bool
	Idle          bool
	Allowed       bool
	NeedsReview   bool
	StrictBlocked bool
	Reason        string
}

func activityGapLimit(cfg *config.Config) time.Duration {
	interval := cfg.Schedule.IntervalMinutes
	if interval <= 0 {
		interval = 5
	}
	grace := cfg.Activity.StartupGraceSeconds
	if grace < 0 {
		grace = 0
	}
	limit := time.Duration(interval)*2*time.Minute + time.Duration(grace)*time.Second
	if limit < time.Minute {
		limit = time.Minute
	}
	return limit
}

func activityIdleDuration(cfg *config.Config) time.Duration {
	m := cfg.Schedule.IdleMinutes
	if m <= 0 {
		m = 30
	}
	return time.Duration(m) * time.Minute
}

// evaluateActivity folds the current parsed snapshot into the session's durable
// observation row. It performs no IO; callers persist the returned activity.
//
// Rules:
//   - trusted closed is preserved only while source path, message snapshot and
//     message identities remain unchanged;
//   - any new/changed snapshot starts a fresh stability window at now;
//   - disappearing/truncated messages start review and never imply deletion;
//   - clock rollback or an observation gap restarts the stability window;
//   - idle requires continuous unchanged observation for IdleMinutes;
//   - strict mode blocks idle until the user explicitly allows the snapshot.
func (a *App) evaluateActivity(prev *store.SessionActivity, ref model.SessionRef, ps *PreparedSession, project string, now time.Time) (*store.SessionActivity, ActivityDecision) {
	now = now.UTC()
	nowStr := formatActivityTime(now)
	fp := preparedActivityFingerprint(ps)
	lastEvent := ""
	if !fp.LastEvent.IsZero() {
		lastEvent = formatActivityTime(fp.LastEvent)
	}
	idleDuration := activityIdleDuration(a.Cfg)
	gapLimit := activityGapLimit(a.Cfg)
	strict := a.Cfg.Activity.Strict

	var cur store.SessionActivity
	if prev != nil {
		cur = *prev
	}
	cur.Agent = ref.Agent
	cur.SourceID = ref.SourceID
	cur.SourcePath = ref.SourcePath
	cur.Project = project

	// A verified trusted close stays closed as long as its bound snapshot is
	// unchanged. Any difference reopens observation rather than silently
	// carrying the close forward.
	if prev != nil && prev.State == store.ActivityClosed {
		if prev.ClosedSourcePath == ref.SourcePath &&
			prev.ClosedSourceHash == fp.Hash &&
			prev.ClosedMessageCount == fp.Count &&
			prev.ClosedMessageIDs == fp.IDsJSON {
			cur.State = store.ActivityClosed
			cur.LastSeenAt = nowStr
			cur.LastEventAt = lastEvent
			cur.LastSourceHash = fp.Hash
			cur.LastMessageCount = fp.Count
			cur.LastMessageIDs = fp.IDsJSON
			cur.UpdatedAt = nowStr
			if cur.LastMessageIDs == "" {
				cur.LastMessageIDs = "[]"
			}
			if cur.ClosedMessageIDs == "" {
				cur.ClosedMessageIDs = "[]"
			}
			return &cur, ActivityDecision{
				Ready:  true,
				Closed: true,
				Reason: "trusted close confirmed and snapshot unchanged",
			}
		}
	}

	hadPrev := prev != nil
	changed := true
	lost := false
	if hadPrev {
		changed = prev.LastSourceHash != fp.Hash ||
			prev.LastMessageCount != fp.Count ||
			prev.LastMessageIDs != fp.IDsJSON
		if prev.State == store.ActivityClosed {
			lost = messagesLost(prev.ClosedMessageIDs, fp.IDs) || fp.Count < prev.ClosedMessageCount
		} else if changed {
			lost = messagesLost(prev.LastMessageIDs, fp.IDs) || fp.Count < prev.LastMessageCount
		} else {
			lost = messagesLost(prev.LastMessageIDs, fp.IDs) || fp.Count < prev.LastMessageCount
		}
	}

	// Explicit close invalidated: clear the close marker before rebuilding an
	// open observation window.
	if hadPrev && prev.State == store.ActivityClosed {
		cur.State = store.ActivityActive
		cur.ClosedAt = ""
		cur.ClosedReason = ""
		cur.ClosedBy = ""
		cur.ClosedSourceHash = ""
		cur.ClosedSourcePath = ""
		cur.ClosedMessageCount = 0
		cur.ClosedMessageIDs = "[]"
		cur.IdleAllowed = false
		cur.IdleAllowedAt = ""
		changed = true
	}

	if !hadPrev {
		cur.State = store.ActivityActive
		cur.LastChangeAt = nowStr
		cur.LastSeenAt = nowStr
		cur.NeedsReview = false
		cur.ReviewReason = ""
		cur.IdleAllowed = false
		cur.IdleAllowedAt = ""
	} else {
		lastSeen := parseActivityTime(prev.LastSeenAt)
		lastChange := parseActivityTime(prev.LastChangeAt)
		gapBroken := lastSeen.IsZero() || lastChange.IsZero() ||
			now.Before(lastSeen) || now.Before(lastChange) ||
			now.Sub(lastSeen) > gapLimit

		if changed {
			cur.LastChangeAt = nowStr
			cur.IdleAllowed = false
			cur.IdleAllowedAt = ""
			cur.State = store.ActivityActive
			if lost {
				cur.NeedsReview = true
				cur.ReviewReason = "source truncated or previously seen messages disappeared; confirm close or explicitly allow before scheduled update"
				cur.State = store.ActivityObserving
			} else if cur.NeedsReview {
				// A pending review stays pending until an explicit confirmation
				// or allow decision; new activity alone does not approve loss.
				cur.State = store.ActivityObserving
			}
		} else if gapBroken {
			// Observation gap or clock rollback: restart the stability window
			// and do not count the missing interval as stable observation.
			cur.LastChangeAt = nowStr
			if cur.State != store.ActivityObserving && cur.State != store.ActivityClosed {
				cur.State = store.ActivityActive
			}
		}
		cur.LastSeenAt = nowStr
	}

	if cur.NeedsReview && cur.State != store.ActivityClosed {
		cur.State = store.ActivityObserving
	}

	cur.LastEventAt = lastEvent
	cur.LastSourceHash = fp.Hash
	cur.LastMessageCount = fp.Count
	cur.LastMessageIDs = fp.IDsJSON
	if cur.LastMessageIDs == "" {
		cur.LastMessageIDs = "[]"
	}
	if cur.ClosedMessageIDs == "" {
		cur.ClosedMessageIDs = "[]"
	}
	cur.UpdatedAt = nowStr

	idleReady := false
	if cur.State != store.ActivityClosed && !cur.NeedsReview {
		lastChange := parseActivityTime(cur.LastChangeAt)
		if !lastChange.IsZero() && !now.Before(lastChange) && now.Sub(lastChange) >= idleDuration {
			cur.State = store.ActivityIdle
			idleReady = true
		}
	}

	dec := ActivityDecision{
		Idle:        cur.State == store.ActivityIdle,
		Closed:      cur.State == store.ActivityClosed,
		Allowed:     cur.IdleAllowed,
		NeedsReview: cur.NeedsReview,
	}
	switch {
	case cur.State == store.ActivityClosed:
		dec.Ready = true
		dec.Reason = "trusted close confirmed"
	case cur.NeedsReview:
		dec.Ready = false
		dec.Reason = cur.ReviewReason
	case idleReady:
		if strict && !cur.IdleAllowed {
			dec.StrictBlocked = true
			dec.Ready = false
			dec.Reason = "idle snapshot requires explicit allow in strict mode"
		} else {
			dec.Ready = true
			dec.Reason = "stable idle snapshot"
		}
	default:
		dec.Ready = false
		dec.Reason = fmt.Sprintf("observing active session since %s", cur.LastChangeAt)
	}
	if dec.Idle && dec.Allowed && strict && dec.Ready {
		dec.Reason = "stable idle snapshot explicitly allowed"
	}
	return &cur, dec
}

// ActivityCommandResult is returned by activity confirm/allow commands.
type ActivityCommandResult struct {
	SessionID int64  `json:"session_id"`
	Agent     string `json:"agent"`
	SourceID  string `json:"source_id"`
	State     string `json:"state"`
	Allowed   bool   `json:"idle_allowed,omitempty"`
	Reason    string `json:"reason,omitempty"`
	ClosedAt  string `json:"closed_at,omitempty"`
}

func activitySessionRef(a *App, key string) (*store.Session, model.SessionRef, error) {
	if a.Store == nil {
		return nil, model.SessionRef{}, errors.New("state database not found; run `s2o init` first")
	}
	sess, err := a.Store.ResolveSession(key)
	if err != nil {
		return nil, model.SessionRef{}, err
	}
	return sess, sessionRefFromStore(sess), nil
}

func (a *App) activityPreparedRef(key string) (*store.Session, model.SessionRef, *PreparedSession, error) {
	if a.Store == nil {
		return nil, model.SessionRef{}, nil, errors.New("state database not found; run `s2o init` first")
	}
	sess, ref, err := activitySessionRef(a, key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, model.SessionRef{}, nil, err
	}
	if errors.Is(err, store.ErrNotFound) {
		// Activity gating runs before a session has ever been archived, so a
		// confirm/allow command may target a source not yet in `sessions`.
		// Resolve it from the current trusted main inventory instead.
		ref, err = a.resolveActivitySource(key)
		if err != nil {
			return nil, model.SessionRef{}, nil, err
		}
		sess = nil
	}
	ps, err := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false, MinUserMessages: MinimumUserMessages})
	if err != nil {
		return nil, model.SessionRef{}, nil, fmt.Errorf("prepare session source: %w", err)
	}
	if len(ps.Messages) == 0 {
		return nil, model.SessionRef{}, nil, errors.New("cannot bind activity state to an empty session")
	}
	return sess, ref, ps, nil
}

func (a *App) resolveActivitySource(key string) (model.SessionRef, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return model.SessionRef{}, errors.New("empty session id")
	}
	excluded, err := a.Store.ListBlacklistedPaths()
	if err != nil {
		return model.SessionRef{}, err
	}
	inv := source.ScanInventoryWithOptions(source.ScanOptions{
		PiRoot:        a.Cfg.Sources.PiRoot,
		DshHomes:      a.Cfg.Sources.DshRoots(),
		ExcludedPaths: excluded,
	})
	mainRefs := make([]model.SessionRef, 0, len(inv.All()))
	for _, ref := range inv.All() {
		if ref.SourceKind == model.KindMain {
			mainRefs = append(mainRefs, ref)
		}
	}
	unique, _ := uniqueMainRefs(mainRefs)
	var exact, prefix []model.SessionRef
	for _, ref := range unique {
		if ref.SourceID == key {
			exact = append(exact, ref)
		} else if strings.HasPrefix(ref.SourceID, key) {
			prefix = append(prefix, ref)
		}
	}
	matches := exact
	if len(matches) == 0 {
		matches = prefix
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return model.SessionRef{}, fmt.Errorf("session id %q is ambiguous (%d source matches)", key, len(matches))
	}
	return model.SessionRef{}, fmt.Errorf("session %q not found among stored sessions or trusted main sources", key)
}

// ConfirmSessionClosed records an explicit trusted close bound to the current
// parsed snapshot. Later source changes invalidate it automatically.
func (a *App) ConfirmSessionClosed(key, reason, by string) (*ActivityCommandResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	sess, ref, ps, err := a.activityPreparedRef(key)
	if err != nil {
		return nil, err
	}
	now := a.now()
	nowStr := formatActivityTime(now)
	fp := preparedActivityFingerprint(ps)
	prev, err := a.Store.GetSessionActivity(ref.Agent, ref.SourceID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, store.ErrNotFound) {
		prev = nil
	}
	var act store.SessionActivity
	if prev != nil {
		act = *prev
	}
	project, ok := a.sessionProject(ref, nil)
	if !ok {
		project = ""
	}
	act.Agent = ref.Agent
	act.SourceID = ref.SourceID
	act.SourcePath = ref.SourcePath
	act.Project = project
	act.State = store.ActivityClosed
	act.LastSeenAt = nowStr
	act.LastChangeAt = nowStr
	act.LastEventAt = ""
	if !fp.LastEvent.IsZero() {
		act.LastEventAt = formatActivityTime(fp.LastEvent)
	}
	act.LastSourceHash = fp.Hash
	act.LastMessageCount = fp.Count
	act.LastMessageIDs = fp.IDsJSON
	act.NeedsReview = false
	act.ReviewReason = ""
	act.IdleAllowed = false
	act.IdleAllowedAt = ""
	act.ClosedAt = nowStr
	act.ClosedReason = strings.TrimSpace(reason)
	if strings.TrimSpace(by) == "" {
		by = "user"
	}
	act.ClosedBy = strings.TrimSpace(by)
	act.ClosedSourceHash = fp.Hash
	act.ClosedSourcePath = ref.SourcePath
	act.ClosedMessageCount = fp.Count
	act.ClosedMessageIDs = fp.IDsJSON
	act.UpdatedAt = nowStr
	if act.LastMessageIDs == "" {
		act.LastMessageIDs = "[]"
	}
	if act.ClosedMessageIDs == "" {
		act.ClosedMessageIDs = "[]"
	}
	if err := a.Store.UpsertSessionActivity(&act); err != nil {
		return nil, err
	}
	var sessionID int64
	if sess != nil {
		sessionID = sess.ID
	}
	return &ActivityCommandResult{
		SessionID: sessionID,
		Agent:     ref.Agent,
		SourceID:  ref.SourceID,
		State:     store.ActivityClosed,
		Reason:    act.ClosedReason,
		ClosedAt:  nowStr,
	}, nil
}

// AllowSessionIdle explicitly allows the current snapshot to be archived as
// idle in strict mode. It clears a review hold but never fabricates a close.
func (a *App) AllowSessionIdle(key, reason, by string) (*ActivityCommandResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	sess, ref, ps, err := a.activityPreparedRef(key)
	if err != nil {
		return nil, err
	}
	now := a.now()
	nowStr := formatActivityTime(now)
	fp := preparedActivityFingerprint(ps)
	prev, err := a.Store.GetSessionActivity(ref.Agent, ref.SourceID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if errors.Is(err, store.ErrNotFound) {
		prev = nil
	}
	var act store.SessionActivity
	if prev != nil {
		act = *prev
	}
	project, ok := a.sessionProject(ref, nil)
	if !ok {
		project = ""
	}
	act.Agent = ref.Agent
	act.SourceID = ref.SourceID
	act.SourcePath = ref.SourcePath
	act.Project = project
	act.NeedsReview = false
	act.ReviewReason = ""
	act.IdleAllowed = true
	act.IdleAllowedAt = nowStr
	if prev == nil {
		act.State = store.ActivityActive
		act.LastChangeAt = nowStr
		act.LastSeenAt = nowStr
		act.ClosedMessageIDs = "[]"
	} else {
		changed := prev.LastSourceHash != fp.Hash ||
			prev.LastMessageCount != fp.Count ||
			prev.LastMessageIDs != fp.IDsJSON
		if prev.State == store.ActivityClosed {
			// Keeping a verified close remains valid if the snapshot is
			// unchanged; a changed snapshot reopens observation instead.
			if prev.ClosedSourcePath == ref.SourcePath &&
				prev.ClosedSourceHash == fp.Hash &&
				prev.ClosedMessageCount == fp.Count &&
				prev.ClosedMessageIDs == fp.IDsJSON {
				act.State = store.ActivityClosed
			} else {
				act.State = store.ActivityActive
				act.ClosedAt = ""
				act.ClosedReason = ""
				act.ClosedBy = ""
				act.ClosedSourceHash = ""
				act.ClosedSourcePath = ""
				act.ClosedMessageCount = 0
				act.ClosedMessageIDs = "[]"
				act.LastChangeAt = nowStr
			}
		} else if changed {
			act.State = store.ActivityActive
			act.LastChangeAt = nowStr
		} else {
			lastSeen := parseActivityTime(prev.LastSeenAt)
			if lastSeen.IsZero() || now.Before(lastSeen) || now.Sub(lastSeen) > activityGapLimit(a.Cfg) {
				act.LastChangeAt = nowStr
				act.State = store.ActivityActive
			}
		}
		if act.State == "" {
			act.State = store.ActivityActive
		}
	}
	act.LastSeenAt = nowStr
	act.LastSourceHash = fp.Hash
	act.LastMessageCount = fp.Count
	act.LastMessageIDs = fp.IDsJSON
	act.LastEventAt = ""
	if !fp.LastEvent.IsZero() {
		act.LastEventAt = formatActivityTime(fp.LastEvent)
	}
	act.UpdatedAt = nowStr
	if act.LastMessageIDs == "" {
		act.LastMessageIDs = "[]"
	}
	if act.ClosedMessageIDs == "" {
		act.ClosedMessageIDs = "[]"
	}
	if err := a.Store.UpsertSessionActivity(&act); err != nil {
		return nil, err
	}
	var sessionID int64
	if sess != nil {
		sessionID = sess.ID
	}
	return &ActivityCommandResult{
		SessionID: sessionID,
		Agent:     ref.Agent,
		SourceID:  ref.SourceID,
		State:     act.State,
		Allowed:   true,
		Reason:    strings.TrimSpace(reason),
	}, nil
}
