package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/gitsync"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type TransferRequest struct {
	SessionKey       string `json:"session"`
	ToDeviceID       string `json:"to_device_id"`
	ToInstallID      string `json:"to_install_id"`
	Reason           string `json:"reason,omitempty"`
	OldDeviceOffline bool   `json:"old_device_offline,omitempty"`
	OfflineAck       bool   `json:"offline_ack,omitempty"`
	Confirm          bool   `json:"confirm,omitempty"`
}

type TransferPreview struct {
	SessionID     int64    `json:"session_id"`
	Agent         string   `json:"agent"`
	SourceID      string   `json:"source_id"`
	RawPath       string   `json:"raw_path"`
	FromDeviceID  string   `json:"from_device_id"`
	FromInstallID string   `json:"from_install_id"`
	FromEpoch     int      `json:"from_epoch"`
	ToDeviceID    string   `json:"to_device_id"`
	ToInstallID   string   `json:"to_install_id"`
	ToEpoch       int      `json:"to_epoch"`
	Checks        []string `json:"checks,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
	Blockers      []string `json:"blockers,omitempty"`
	Ready         bool     `json:"ready"`
}

type TransferResult struct {
	Preview    *TransferPreview `json:"preview"`
	Applied    bool             `json:"applied"`
	TransferID int64            `json:"transfer_id,omitempty"`
	NoteHash   string           `json:"note_hash,omitempty"`
}

func (p *TransferPreview) blocker(msg string) { p.Blockers = append(p.Blockers, msg) }
func (p *TransferPreview) check(msg string)   { p.Checks = append(p.Checks, msg) }
func (p *TransferPreview) warning(msg string) { p.Warnings = append(p.Warnings, msg) }

func validTransferID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func (a *App) transferPreview(req TransferRequest) (*store.Session, *render.ManagementBlock, *TransferPreview, error) {
	if a.Store == nil {
		return nil, nil, nil, errors.New("state database not available")
	}
	sess, err := a.Store.ResolveSession(req.SessionKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("resolve session %q: %w", req.SessionKey, err)
	}
	pv := &TransferPreview{
		SessionID:     sess.ID,
		Agent:         sess.Agent,
		SourceID:      sess.SourceID,
		RawPath:       sess.RawPath,
		FromDeviceID:  sess.OwnerDeviceID,
		FromInstallID: sess.OwnerInstallID,
		FromEpoch:     sess.OwnerEpoch,
		ToDeviceID:    strings.TrimSpace(req.ToDeviceID),
		ToInstallID:   strings.TrimSpace(req.ToInstallID),
	}
	if sess.Status != store.StatusArchived && sess.Status != store.StatusApprovedHistory {
		pv.blocker("session is not archived/approved; resolve history before transfer")
	}
	if !validTransferID(pv.ToDeviceID) {
		pv.blocker("--to-device must be a non-empty device id ([A-Za-z0-9._-], max 128)")
	}
	if !validTransferID(pv.ToInstallID) {
		pv.blocker("--to-install must be a non-empty install id ([A-Za-z0-9._-], max 128)")
	}
	if pv.ToDeviceID == a.deviceID() && pv.ToInstallID == a.installID() {
		pv.blocker("target device/install is already the current owner")
	}
	block, body, perr := func() (*render.ManagementBlock, string, error) {
		full, err := a.safeVaultPath(sess.RawPath)
		if err != nil {
			return nil, "", err
		}
		b, err := os.ReadFile(full)
		if err != nil {
			return nil, "", err
		}
		mb, bd, err := render.ParseManagementBlock(string(b))
		if err != nil {
			return nil, "", err
		}
		return mb, bd, nil
	}()
	if perr != nil {
		pv.blocker("management block unavailable: " + perr.Error())
		pv.Ready = false
		return sess, nil, pv, nil
	}
	_ = body
	if err := a.managementMatchesSession(sess, block); err != nil {
		pv.blocker(err.Error())
	}
	if block.OwnerDeviceID != a.deviceID() || block.OwnerInstallID != a.installID() {
		pv.blocker(fmt.Sprintf("note owner %s/%s is not this installation (%s/%s)", block.OwnerDeviceID, block.OwnerInstallID, a.deviceID(), a.installID()))
	}
	if sess.OwnerDeviceID != block.OwnerDeviceID || sess.OwnerInstallID != block.OwnerInstallID || sess.OwnerEpoch != block.OwnerEpoch {
		pv.blocker(fmt.Sprintf("index owner %s/%s@%d does not match note %s/%s@%d", sess.OwnerDeviceID, sess.OwnerInstallID, sess.OwnerEpoch, block.OwnerDeviceID, block.OwnerInstallID, block.OwnerEpoch))
	}
	if block.OwnerEpoch < 1 || block.OwnerEpoch != sess.OwnerEpoch {
		pv.blocker("invalid or inconsistent owner epoch")
	}
	if len(pv.Blockers) == 0 {
		pv.check("note identity, ownership and epoch match local index")
	}
	// Source sanity check: both sides need the same source snapshot before handoff.
	srcErr := func() error {
		ps, err := a.PrepareWithOptions(sessionRefFromStored(sess), PrepareOptions{AllowTitleModel: false})
		if err != nil {
			return err
		}
		if sess.SourceHash != "" && ps.SourceHash != sess.SourceHash {
			return fmt.Errorf("source snapshot changed since last scan; run s2o scan before transfer")
		}
		return nil
	}()
	if srcErr != nil {
		if req.OldDeviceOffline && req.OfflineAck {
			pv.warning("source verification skipped by explicit offline acknowledgment: " + srcErr.Error())
		} else {
			pv.blocker("source check: " + srcErr.Error())
		}
	} else {
		pv.check("local source snapshot matches archived/indexed source hash")
	}
	if req.OldDeviceOffline && !req.OfflineAck {
		pv.blocker("old device declared offline but risk not acknowledged; repeat with --offline-ack-old to accept recovery risk")
	}
	conflicts, err := a.ValidateManagedFiles()
	if err != nil {
		pv.blocker("managed file check: " + err.Error())
	} else if len(conflicts) > 0 {
		pv.blocker("managed note conflicts: " + strings.Join(conflicts, "; "))
	} else {
		pv.check("managed files match last recorded hashes")
	}
	if latest, err := a.Store.LatestGitTxn(); err == nil && latest != nil {
		if latest.Status == "pending" {
			pv.blocker(fmt.Sprintf("unfinished git transaction #%d must be recovered before transfer", latest.ID))
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		pv.blocker("git transaction check: " + err.Error())
	}
	// Remote/unpushed verification. If Git remote is configured, require a clean
	// worktree and no ahead/behind divergence; otherwise make the limitation explicit.
	if strings.TrimSpace(a.Cfg.Git.Remote) != "" {
		pub, gerr := gitsync.New(gitsync.Config{
			Repo:      a.Cfg.VaultRepo,
			Remote:    a.Cfg.Git.Remote,
			Branch:    a.Cfg.Git.Branch,
			UserName:  a.Cfg.Git.UserName,
			UserEmail: a.Cfg.Git.UserEmail,
		})
		if gerr != nil {
			pv.blocker("git check: " + gerr.Error())
		} else {
			st, ierr := pub.Inspect(context.Background(), true)
			if ierr != nil {
				pv.blocker("git remote/worktree check: " + ierr.Error())
			} else {
				if len(st.Dirty) > 0 {
					pv.blocker("uncommitted vault changes must be synced first: " + strings.Join(st.Dirty, ", "))
				}
				if st.Behind > 0 {
					pv.blocker(fmt.Sprintf("local branch is %d commit(s) behind remote; pull/sync before transfer", st.Behind))
				}
				if st.Ahead > 0 {
					pv.blocker(fmt.Sprintf("local branch has %d unpushed commit(s); sync before transfer", st.Ahead))
				}
				if !st.HasUpstream {
					pv.blocker("remote branch not found; cannot verify remote copy before transfer")
				}
				if len(st.Dirty) == 0 && st.Behind == 0 && st.Ahead == 0 && st.HasUpstream {
					pv.check("worktree clean and local branch matches remote branch")
				}
			}
		}
	} else {
		pv.warning("git.remote is not configured; remote copy/unpushed commits could not be verified")
	}
	pv.ToEpoch = block.OwnerEpoch + 1
	pv.Ready = len(pv.Blockers) == 0
	return sess, block, pv, nil
}

// TransferPreview performs all read-only checks for an ownership handoff.
func (a *App) TransferPreview(req TransferRequest) (*TransferPreview, error) {
	_, _, pv, err := a.transferPreview(req)
	return pv, err
}

// Transfer validates and (with Confirm) increments owner_epoch on the existing
// note and local index. It never rewrites history and never auto-claims on
// another installation; the target device adopts ownership only after pulling
// and running rebuild/scan while its install id matches the note.
func (a *App) Transfer(req TransferRequest) (*TransferResult, error) {
	if !req.Confirm {
		return nil, errors.New("transfer requires explicit confirmation (--confirm); run transfer preview first")
	}
	if a.Store == nil {
		return nil, errors.New("state database not available")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	sess, _, pv, err := a.transferPreview(req)
	if err != nil {
		return nil, err
	}
	if !pv.Ready {
		return &TransferResult{Preview: pv, Applied: false}, fmt.Errorf("transfer blocked:\n  - %s", strings.Join(pv.Blockers, "\n  - "))
	}
	// Reload the note and verify it has not changed since preview.
	full, err := a.safeVaultPath(sess.RawPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	mb, body, err := render.ParseManagementBlock(string(raw))
	if err != nil {
		return nil, fmt.Errorf("parse management block: %w", err)
	}
	if mb.OwnerEpoch != pv.FromEpoch || mb.OwnerDeviceID != pv.FromDeviceID || mb.OwnerInstallID != pv.FromInstallID {
		return nil, errors.New("note owner changed since preview; retry transfer preview")
	}
	mb.OwnerDeviceID = pv.ToDeviceID
	mb.OwnerInstallID = pv.ToInstallID
	mb.OwnerEpoch = pv.ToEpoch
	content, err := render.EncodeManagementBlock(body, mb)
	if err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = fmt.Sprintf("ownership transfer from %s/%s to %s/%s", pv.FromDeviceID, pv.FromInstallID, pv.ToDeviceID, pv.ToInstallID)
	}
	tr := &store.OwnershipTransfer{
		SessionID:     sess.ID,
		Agent:         sess.Agent,
		SourceID:      sess.SourceID,
		FromDeviceID:  pv.FromDeviceID,
		FromInstallID: pv.FromInstallID,
		FromEpoch:     pv.FromEpoch,
		ToDeviceID:    pv.ToDeviceID,
		ToInstallID:   pv.ToInstallID,
		ToEpoch:       pv.ToEpoch,
		Status:        "pending",
		Reason:        reason,
	}
	id, err := a.Store.CreateOwnershipTransfer(tr)
	if err != nil {
		return nil, err
	}
	res := &TransferResult{Preview: pv, TransferID: id}
	if _, err := a.writeManaged(sess.RawPath, "raw", sess.ID, []byte(content)); err != nil {
		_ = a.Store.UpdateOwnershipTransferStatus(id, "failed")
		return res, fmt.Errorf("write transferred note: %w", err)
	}
	sess.OwnerDeviceID = pv.ToDeviceID
	sess.OwnerInstallID = pv.ToInstallID
	sess.OwnerEpoch = pv.ToEpoch
	sess.NoteHash = store.FileSHA256([]byte(content))
	if err := a.Store.UpdateSession(sess); err != nil {
		_ = a.Store.UpdateOwnershipTransferStatus(id, "failed")
		return res, fmt.Errorf("update index after transfer (note already updated; next scan/rebuild can adopt): %w", err)
	}
	if err := a.Store.UpdateOwnershipTransferStatus(id, "confirmed"); err != nil {
		return res, err
	}
	res.Applied = true
	res.NoteHash = sess.NoteHash
	return res, nil
}
