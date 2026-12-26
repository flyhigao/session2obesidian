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

type StatusResult struct {
	DeviceName     string               `json:"device_name"`
	Timezone       string               `json:"timezone"`
	VaultRepo      string               `json:"vault_repo"`
	ConfigPath     string               `json:"config_path"`
	BaselineAt     string               `json:"baseline_at,omitempty"`
	StatusCounts   map[string]int       `json:"status_counts"`
	PendingHistory []PendingSessionInfo `json:"pending_history,omitempty"`
	Conflicts      []string             `json:"conflicts,omitempty"`
	LatestGitTxn   *store.GitTxn        `json:"latest_git_txn,omitempty"`
	ManagedFiles   int                  `json:"managed_files"`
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
	for _, s := range sessions {
		res.StatusCounts[s.Status]++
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
	return res, nil
}
