package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/gitsync"
)

type SyncResult struct {
	TxnID     int64    `json:"txn_id"`
	Status    string   `json:"status"`
	Commit    string   `json:"commit,omitempty"`
	Committed bool     `json:"committed"`
	Pushed    bool     `json:"pushed"`
	Pulled    bool     `json:"pulled"`
	Message   string   `json:"message,omitempty"`
	Paths     []string `json:"paths,omitempty"`
}

// Sync commits and pushes only managed note paths (raw notes + project notes)
// for the P0 single-machine manual workflow. No remote initialization, force
// push, reset or rebase is ever performed.
func (a *App) Sync(ctx context.Context, message string) (*SyncResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	conflicts, err := a.ValidateManagedFiles()
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		return nil, fmt.Errorf("managed note conflicts detected; resolve manually before sync:\n  - %s", strings.Join(conflicts, "\n  - "))
	}
	unresolved, err := a.unresolvedRuleHashes()
	if err != nil {
		return nil, err
	}
	if len(unresolved) > 0 {
		return nil, fmt.Errorf("sync blocked: redaction rules changed and %d session(s) still retain old-rule notes (%s); run `s2o rules check`, review/rotate exposed credentials, and re-scan before publishing", len(unresolved), strings.Join(unresolved, ", "))
	}
	managed, err := a.Store.ListManagedFiles()
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(managed))
	for p := range managed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, errors.New("no managed notes to sync; run `s2o scan` first")
	}
	if strings.TrimSpace(message) == "" {
		message = fmt.Sprintf("s2o sync from %s %s", a.Cfg.DeviceName, time.Now().In(a.Loc).Format("2006-01-02 15:04:05"))
	}
	pub, err := gitsync.New(gitsync.Config{
		Repo:      a.Cfg.VaultRepo,
		Remote:    a.Cfg.Git.Remote,
		Branch:    a.Cfg.Git.Branch,
		UserName:  a.Cfg.Git.UserName,
		UserEmail: a.Cfg.Git.UserEmail,
	})
	if err != nil {
		return nil, err
	}
	txnID, err := a.Store.InsertGitTxn("manual_sync", "pending", paths, message, "")
	if err != nil {
		return nil, err
	}
	gres, syncErr := pub.Sync(ctx, message, paths)
	res := &SyncResult{
		TxnID:     txnID,
		Commit:    gres.Commit,
		Committed: gres.Committed,
		Pushed:    gres.Pushed,
		Pulled:    gres.Pulled,
		Message:   gres.Message,
		Paths:     paths,
	}
	if syncErr != nil {
		res.Status = "failed"
		_ = a.Store.UpdateGitTxn(txnID, "failed", gres.Commit, syncErr.Error())
		return res, syncErr
	}
	switch {
	case gres.Pushed:
		res.Status = "pushed"
	case gres.Committed:
		res.Status = "committed"
	case gres.Pulled:
		res.Status = "pulled"
	default:
		res.Status = "up_to_date"
	}
	if err := a.Store.UpdateGitTxn(txnID, res.Status, gres.Commit, ""); err != nil {
		return res, err
	}
	return res, nil
}
