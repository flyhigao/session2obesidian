package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/gitsync"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type SyncResult struct {
	TxnID     int64    `json:"txn_id"`
	Status    string   `json:"status"`
	Commit    string   `json:"commit,omitempty"`
	Committed bool     `json:"committed"`
	Pushed    bool     `json:"pushed"`
	Pulled    bool     `json:"pulled"`
	Rebased   bool     `json:"rebased,omitempty"`
	Attempts  int      `json:"attempts,omitempty"`
	Message   string   `json:"message,omitempty"`
	Paths     []string `json:"paths,omitempty"`
}

func (a *App) newPublisher() (*gitsync.Publisher, error) {
	var pub *gitsync.Publisher
	cfg := gitsync.Config{
		Repo:         a.Cfg.VaultRepo,
		Remote:       a.Cfg.Git.Remote,
		Branch:       a.Cfg.Git.Branch,
		UserName:     a.Cfg.Git.UserName,
		UserEmail:    a.Cfg.Git.UserEmail,
		RetryLimit:   a.Cfg.Git.RetryLimit,
		RetryBackoff: time.Duration(a.Cfg.Git.RetryBackoffSeconds) * time.Second,
		ValidateRemote: func(ctx context.Context, rev string) error {
			return a.validateRemoteState(ctx, pub, rev)
		},
	}
	p, err := gitsync.New(cfg)
	if err != nil {
		return nil, err
	}
	pub = p
	return pub, nil
}

// validateRemoteState verifies every published raw note before a push or
// reconciliation decision: management block version, identity path, duplicate
// ownership, and vocabulary version/hash consistency.
func (a *App) validateRemoteState(ctx context.Context, pub *gitsync.Publisher, rev string) error {
	files, err := pub.ListFiles(ctx, rev, a.Cfg.RawSessionsDir)
	if err != nil {
		return err
	}
	seenIdentity := map[string]string{}
	seenPath := map[string]string{}
	vocabHashes := map[int]string{}
	type localSessionState struct {
		rawPath      string
		ownerDevice  string
		ownerInstall string
		ownerEpoch   int
	}
	localSessions := map[string]localSessionState{}
	localPaths := map[string]bool{}
	if a.Store != nil {
		sessions, serr := a.Store.ListSessions()
		if serr != nil {
			return serr
		}
		for i := range sessions {
			s := sessions[i]
			localSessions[s.Agent+"\x00"+s.SourceID] = localSessionState{
				rawPath: s.RawPath, ownerDevice: s.OwnerDeviceID,
				ownerInstall: s.OwnerInstallID, ownerEpoch: s.OwnerEpoch,
			}
			if s.RawPath != "" {
				localPaths[s.RawPath] = true
			}
		}
	}
	for _, path := range files {
		if !strings.HasSuffix(strings.ToLower(path), ".md") {
			continue
		}
		raw, rerr := pub.ShowFile(ctx, rev, path)
		if rerr != nil {
			return fmt.Errorf("%s: %w", path, rerr)
		}
		block, _, perr := render.ParseManagementBlock(string(raw))
		if perr != nil {
			// A fresh s2o installation may publish into a vault that already
			// contains legacy pre-management-block raw notes. Leave those
			// untracked notes alone, but never tolerate a missing block on a
			// path this installation manages.
			if errors.Is(perr, render.ErrManagementMissing) && !localPaths[path] {
				continue
			}
			return fmt.Errorf("%s: %w", path, perr)
		}
		identity := block.Agent + "\x00" + block.SourceID
		if prev, ok := seenIdentity[identity]; ok && prev != path {
			return fmt.Errorf("session %s/%s appears at multiple remote paths (%s, %s)", block.Agent, block.SourceID, prev, path)
		}
		seenIdentity[identity] = path
		if block.RawPath != path {
			return fmt.Errorf("%s: management raw path %q does not match remote path", path, block.RawPath)
		}
		if prev, ok := seenPath[path]; ok && prev != identity {
			return fmt.Errorf("%s: remote path claimed by multiple sessions", path)
		}
		seenPath[path] = identity
		if ls, ok := localSessions[identity]; ok {
			if ls.rawPath != "" && ls.rawPath != path {
				return fmt.Errorf("session %s/%s exists locally at %s but remotely at %s", block.Agent, block.SourceID, ls.rawPath, path)
			}
			// Ownership epochs are monotonic. A remote note with an older epoch
			// than the local index is a pending transfer this device has not
			// published yet, so it may proceed. A remote note with the same epoch
			// but another owner is inconsistent. A newer remote epoch is only
			// safe when the remote owner is this installation (the designated
			// recipient pulling its new ownership); for any old/other writer,
			// publishing must stop before stale content can be pushed.
			if ls.ownerEpoch > 0 {
				switch {
				case block.OwnerEpoch < ls.ownerEpoch:
					// Local ownership/transfer is ahead and pending publication.
				case block.OwnerEpoch > ls.ownerEpoch:
					if block.OwnerDeviceID != a.deviceID() || block.OwnerInstallID != a.installID() {
						return fmt.Errorf("session %s/%s remote ownership %s/%s epoch %d is newer than local epoch %d; old or other installation must not publish", block.Agent, block.SourceID, block.OwnerDeviceID, block.OwnerInstallID, block.OwnerEpoch, ls.ownerEpoch)
					}
				default:
					if block.OwnerDeviceID != ls.ownerDevice || block.OwnerInstallID != ls.ownerInstall {
						return fmt.Errorf("session %s/%s remote owner %s/%s conflicts with local index owner %s/%s at epoch %d", block.Agent, block.SourceID, block.OwnerDeviceID, block.OwnerInstallID, ls.ownerDevice, ls.ownerInstall, block.OwnerEpoch)
					}
				}
			}
		}
		if block.VocabVersion > 0 {
			if prev, ok := vocabHashes[block.VocabVersion]; ok && prev != block.VocabHash {
				return fmt.Errorf("vocabulary version %d has conflicting remote hashes", block.VocabVersion)
			}
			vocabHashes[block.VocabVersion] = block.VocabHash
			if a.Vocab != nil && block.VocabVersion == a.Vocab.Version && block.VocabHash != "" && a.vocabHash() != block.VocabHash {
				return fmt.Errorf("vocabulary version %d hash mismatch: local %s remote %s", block.VocabVersion, a.vocabHash(), block.VocabHash)
			}
		}
	}
	return nil
}

func (a *App) validateSyncInputs() ([]string, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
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
	pending, err := a.Store.PendingGitTxns()
	if err != nil {
		return nil, err
	}
	pathSet := map[string]bool{}
	for p := range managed {
		pathSet[p] = true
	}
	for _, t := range pending {
		for _, p := range t.Paths {
			pathSet[p] = true
		}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, errors.New("no managed notes to sync; run `s2o scan` first")
	}
	return paths, nil
}

// migratePendingGitTxns reconciles durable transaction rows with local history
// and the validated remote branch. It lets a pushed-but-unacknowledged commit
// or a crash after local commit be recovered without creating a new commit.
func (a *App) reconcilePendingGitTxns(ctx context.Context, pub *gitsync.Publisher, pending []store.GitTxn) ([]store.GitTxn, error) {
	remaining := make([]store.GitTxn, 0, len(pending))
	for _, t := range pending {
		marker := fmt.Sprintf("txn-%d", t.ID)
		commit := strings.TrimSpace(t.CommitID)
		if found, _ := pub.FindTxnCommit(ctx, marker); found != "" {
			commit = found
			if t.Status != "committed" || t.CommitID != commit {
				_ = a.Store.UpdateGitTxn(t.ID, "committed", commit, "")
			}
			t.Status = "committed"
			t.CommitID = commit
		}
		remoteHas := false
		if commit != "" {
			ok, err := pub.RemoteContains(ctx, commit)
			if err != nil {
				if errors.Is(err, gitsync.ErrRemoteState) {
					return nil, err
				}
				// Offline: keep transaction pending for the actual sync attempt.
			} else {
				remoteHas = ok
			}
		}
		if remoteHas {
			_ = a.Store.UpdateGitTxn(t.ID, "synced", commit, "")
			continue
		}
		remaining = append(remaining, t)
	}
	return remaining, nil
}

// syncLocked performs the durable publish transaction while the caller already
// holds the task locks. It never acquires locks itself.
func (a *App) syncLocked(ctx context.Context, kind, message string) (*SyncResult, error) {
	paths, err := a.validateSyncInputs()
	if err != nil {
		return nil, err
	}
	requestedMessage := strings.TrimSpace(message)
	defaultMessage := fmt.Sprintf("s2o sync from %s %s", a.Cfg.DeviceName, time.Now().In(a.Loc).Format("2006-01-02 15:04:05"))
	if requestedMessage == "" {
		message = defaultMessage
	}
	pub, err := a.newPublisher()
	if err != nil {
		return nil, err
	}
	pending, err := a.Store.PendingGitTxns()
	if err != nil {
		return nil, err
	}
	// If a pending transaction exists, take over its marker and durable row so
	// its original local commit (if any) is pushed rather than orphaned.
	var active *store.GitTxn
	activeFromPending := len(pending) > 0
	if len(pending) > 0 {
		cp := pending[len(pending)-1]
		active = &cp
		if requestedMessage == "" && strings.TrimSpace(active.Message) != "" {
			message = active.Message
		}
	}
	if active == nil {
		txnID, ierr := a.Store.InsertGitTxn(kind, "pending", paths, message, "")
		if ierr != nil {
			return nil, ierr
		}
		active = &store.GitTxn{ID: txnID, Kind: kind, Status: "pending", Paths: paths, Message: message}
	} else {
		// Include the new managed paths in the result while preserving the
		// original transaction row and marker.
		merged := map[string]bool{}
		for _, p := range append(append([]string{}, active.Paths...), paths...) {
			merged[p] = true
		}
		paths = paths[:0]
		for p := range merged {
			paths = append(paths, p)
		}
		sort.Strings(paths)
	}
	txnID := active.ID
	// Recover older transactions first; errors from unreachable remote are
	// allowed to surface through the actual sync call below.
	remaining, rerr := a.reconcilePendingGitTxns(ctx, pub, pending)
	if rerr != nil {
		_ = a.Store.UpdateGitTxn(txnID, "failed", "", rerr.Error())
		return &SyncResult{TxnID: txnID, Status: "failed", Message: rerr.Error(), Paths: paths}, rerr
	}
	// Drop transactions already confirmed remote from the working set.
	stillPending := false
	for _, t := range remaining {
		if t.ID == txnID {
			stillPending = true
		}
	}
	if activeFromPending && !stillPending {
		// The previous attempt already landed on the remote; report recovery
		// without generating a new commit solely because of the stale row.
		// The commit id may have been empty in the durable row (crash after push
		// before acknowledgement); recover it from local/remote history.
		commit := strings.TrimSpace(active.CommitID)
		if commit == "" {
			if found, _ := pub.FindTxnCommit(ctx, fmt.Sprintf("txn-%d", txnID)); found != "" {
				commit = found
			}
		}
		_ = a.Store.UpdateGitTxn(txnID, "synced", commit, "")
		res := &SyncResult{TxnID: txnID, Status: "up_to_date", Commit: commit, Pushed: true, Paths: paths}
		if commit != "" {
			res.Message = "transaction already published; recovered from durable log"
		} else {
			res.Message = "transaction already reconciled with remote; recovered from durable log"
		}
		return res, nil
	}
	var syncPub *gitsync.Publisher
	gcfg := gitsync.Config{
		Repo:         a.Cfg.VaultRepo,
		Remote:       a.Cfg.Git.Remote,
		Branch:       a.Cfg.Git.Branch,
		UserName:     a.Cfg.Git.UserName,
		UserEmail:    a.Cfg.Git.UserEmail,
		RetryLimit:   a.Cfg.Git.RetryLimit,
		RetryBackoff: time.Duration(a.Cfg.Git.RetryBackoffSeconds) * time.Second,
		BeforePush: func(attempt int, commit string) {
			_ = a.Store.IncrementGitTxnAttempt(txnID, "prepared", commit, "")
		},
		ValidateRemote: func(ctx context.Context, rev string) error {
			return a.validateRemoteState(ctx, syncPub, rev)
		},
	}
	pub, err = gitsync.New(gcfg)
	if err != nil {
		return nil, err
	}
	syncPub = pub
	// Re-select a marker for retries of a previously committed transaction.
	marker := fmt.Sprintf("txn-%d", txnID)
	gres, syncErr := pub.SyncWithOptions(ctx, gitsync.SyncOptions{Message: message, ManagedPaths: paths, TxnMarker: marker})
	res := &SyncResult{
		TxnID:     txnID,
		Commit:    gres.Commit,
		Committed: gres.Committed,
		Pushed:    gres.Pushed,
		Pulled:    gres.Pulled,
		Rebased:   gres.Rebased,
		Attempts:  gres.Attempts,
		Message:   gres.Message,
		Paths:     paths,
	}
	if syncErr != nil {
		res.Status = "failed"
		res.Message = syncErr.Error()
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
	storeStatus := res.Status
	if res.Status == "pushed" {
		storeStatus = "synced"
	}
	if err := a.Store.UpdateGitTxn(txnID, storeStatus, gres.Commit, ""); err != nil {
		return res, err
	}
	// Confirm any older transactions whose markers/commits became visible after
	// this push, so the pending queue drains cleanly.
	for _, t := range remaining {
		if t.ID == txnID {
			continue
		}
		commit := strings.TrimSpace(t.CommitID)
		if commit == "" {
			if found, _ := pub.FindTxnCommit(ctx, fmt.Sprintf("txn-%d", t.ID)); found != "" {
				commit = found
			}
		}
		if commit == "" {
			continue
		}
		if ok, _ := pub.RemoteContains(ctx, commit); ok {
			_ = a.Store.UpdateGitTxn(t.ID, "synced", commit, "")
		}
	}
	return res, nil
}

// Sync commits and pushes only managed note paths. All remote decisions first
// validate identity, path and vocabulary state; unknown commits and overlapping
// edits stop safely without force-push or reset.
func (a *App) Sync(ctx context.Context, message string) (*SyncResult, error) {
	if a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	kind := "manual_sync"
	if strings.TrimSpace(message) == "" {
		kind = "auto_publish"
	}
	return a.syncLocked(ctx, kind, message)
}
