package app

import (
	"errors"
	"sort"

	"github.com/flyhigao/session2obesidian/internal/store"
)

type PendingSessionInfo struct {
	ID        int64  `json:"id"`
	Agent     string `json:"agent"`
	SourceID  string `json:"source_id"`
	Title     string `json:"title,omitempty"`
	Project   string `json:"project,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
}

type ActivityInfo struct {
	Agent        string `json:"agent"`
	SourceID     string `json:"source_id"`
	Title        string `json:"title,omitempty"`
	Project      string `json:"project,omitempty"`
	State        string `json:"state"`
	LastChangeAt string `json:"last_change_at,omitempty"`
	LastSeenAt   string `json:"last_seen_at,omitempty"`
	LastEventAt  string `json:"last_event_at,omitempty"`
	NeedsReview  bool   `json:"needs_review,omitempty"`
	ReviewReason string `json:"review_reason,omitempty"`
	IdleAllowed  bool   `json:"idle_allowed,omitempty"`
	ClosedAt     string `json:"closed_at,omitempty"`
	ClosedReason string `json:"closed_reason,omitempty"`
	ClosedBy     string `json:"closed_by,omitempty"`
}

type StatusResult struct {
	DeviceName        string               `json:"device_name"`
	Timezone          string               `json:"timezone"`
	VaultRepo         string               `json:"vault_repo"`
	ConfigPath        string               `json:"config_path"`
	BaselineAt        string               `json:"baseline_at,omitempty"`
	StatusCounts      map[string]int       `json:"status_counts"`
	PendingHistory    []PendingSessionInfo `json:"pending_history,omitempty"`
	Conflicts         []string             `json:"conflicts,omitempty"`
	LatestGitTxn      *store.GitTxn        `json:"latest_git_txn,omitempty"`
	ManagedFiles      int                  `json:"managed_files"`
	ActivityCounts    map[string]int       `json:"activity_counts,omitempty"`
	Activities        []ActivityInfo       `json:"activities,omitempty"`
	Schedule          *ScheduleStatus      `json:"schedule,omitempty"`
	EnhancementCounts map[string]int       `json:"enhancement_counts,omitempty"`
	PendingGitTxns    int                  `json:"pending_git_txns"`
}

// Status summarizes session states, pending history, managed conflicts and the
// latest Git transaction without mutating state.
func (a *App) Status() (*StatusResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	res := &StatusResult{
		DeviceName:   a.Cfg.DeviceName,
		Timezone:     a.Cfg.Timezone,
		VaultRepo:    a.Cfg.VaultRepo,
		ConfigPath:   a.Cfg.Path,
		StatusCounts: map[string]int{},
	}
	if v, ok, err := a.Store.GetMeta("baseline_at"); err != nil {
		return nil, err
	} else if ok {
		res.BaselineAt = v
	}
	sessions, err := a.Store.ListSessions()
	if err != nil {
		return nil, err
	}
	titleByKey := map[string]string{}
	for _, s := range sessions {
		res.StatusCounts[s.Status]++
		titleByKey[sourceKey(s.Agent, s.SourceID)] = s.Title
		if s.Status == store.StatusPendingHistory {
			res.PendingHistory = append(res.PendingHistory, PendingSessionInfo{
				ID:        s.ID,
				Agent:     s.Agent,
				SourceID:  s.SourceID,
				Title:     s.Title,
				Project:   s.Project,
				StartedAt: s.StartedAt,
			})
		}
	}
	activities, err := a.Store.ListSessionActivities()
	if err != nil {
		return nil, err
	}
	res.ActivityCounts = map[string]int{}
	for i := range activities {
		act := activities[i]
		res.ActivityCounts[act.State]++
		res.Activities = append(res.Activities, ActivityInfo{
			Agent:        act.Agent,
			SourceID:     act.SourceID,
			Title:        titleByKey[sourceKey(act.Agent, act.SourceID)],
			Project:      act.Project,
			State:        act.State,
			LastChangeAt: act.LastChangeAt,
			LastSeenAt:   act.LastSeenAt,
			LastEventAt:  act.LastEventAt,
			NeedsReview:  act.NeedsReview,
			ReviewReason: act.ReviewReason,
			IdleAllowed:  act.IdleAllowed,
			ClosedAt:     act.ClosedAt,
			ClosedReason: act.ClosedReason,
			ClosedBy:     act.ClosedBy,
		})
	}
	sort.Slice(res.Activities, func(i, j int) bool {
		if res.Activities[i].Agent != res.Activities[j].Agent {
			return res.Activities[i].Agent < res.Activities[j].Agent
		}
		return res.Activities[i].SourceID < res.Activities[j].SourceID
	})
	sort.Slice(res.PendingHistory, func(i, j int) bool {
		if res.PendingHistory[i].StartedAt == res.PendingHistory[j].StartedAt {
			return res.PendingHistory[i].ID < res.PendingHistory[j].ID
		}
		return res.PendingHistory[i].StartedAt < res.PendingHistory[j].StartedAt
	})
	conflicts, err := a.ValidateManagedFiles()
	if err != nil {
		return nil, err
	}
	res.Conflicts = conflicts
	managed, err := a.Store.ListManagedFiles()
	if err != nil {
		return nil, err
	}
	res.ManagedFiles = len(managed)
	if txn, err := a.Store.LatestGitTxn(); err == nil {
		res.LatestGitTxn = txn
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if counts, err := a.Store.ModelSuggestionCounts(); err == nil {
		res.EnhancementCounts = counts
	} else {
		return nil, err
	}
	if pending, err := a.Store.PendingGitTxns(); err == nil {
		res.PendingGitTxns = len(pending)
	} else {
		return nil, err
	}
	if sched, serr := a.ScheduleStatus(); serr == nil {
		res.Schedule = sched
	}
	return res, nil
}
