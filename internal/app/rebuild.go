package app

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

// RebuildPreview describes the read-only comparison between archived notes
// (plus READ-ONLY sources) and the local derived index. Local-only authority
// (fork grants, approvals, ownership transfers, git transaction history) is
// never fabricated from notes.
type RebuildPreview struct {
	Preview          bool     `json:"preview"`
	RawDir           string   `json:"raw_dir"`
	NotesScanned     int      `json:"notes_scanned"`
	ValidNotes       int      `json:"valid_notes"`
	Reconciled       int      `json:"reconciled"`
	ExistingSessions int      `json:"existing_sessions"`
	NewSessions      int      `json:"new_sessions"`
	ChangedSessions  int      `json:"changed_sessions"`
	RemovedSessions  int      `json:"removed_sessions"`
	ManagedFiles     int      `json:"managed_files"`
	Issues           []string `json:"issues,omitempty"`
	BackupPath       string   `json:"backup_path,omitempty"`
	PendingGitTxn    int64    `json:"pending_git_txn,omitempty"`
	Withheld         []string `json:"withheld,omitempty"`
}

type rebuildPlan struct {
	preview RebuildPreview
	items   []store.RebuiltSession
	managed []store.RebuiltManaged
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (a *App) rebuildPlan(backupPath string) (*rebuildPlan, error) {
	if a.Store == nil {
		return nil, errors.New("state database is not available")
	}
	plan := &rebuildPlan{preview: RebuildPreview{Preview: true, RawDir: a.Cfg.RawSessionsDir, BackupPath: backupPath}}
	rawRoot, err := a.safeVaultPath(strings.TrimSuffix(a.Cfg.RawSessionsDir, "/"))
	if err != nil {
		return nil, err
	}
	inv := a.inventory(nil)
	refs := map[string]model.SessionRef{}
	for _, r := range inv.All() {
		refs[sourceKey(r.Agent, r.SourceID)] = r
	}
	existingList, err := a.Store.ListSessions()
	if err != nil {
		return nil, err
	}
	existingByKey := map[string]store.Session{}
	for _, s := range existingList {
		existingByKey[sourceKey(s.Agent, s.SourceID)] = s
	}
	seenSource := map[string]string{}
	noteEntries := []struct {
		rel    string
		block  *render.ManagementBlock
		parsed *render.ParsedRawNote
		hash   string
	}{}
	walkErr := filepath.WalkDir(rawRoot, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != rawRoot {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		rel, rerr := filepath.Rel(a.Cfg.VaultRepo, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if _, serr := a.safeVaultPath(rel); serr != nil {
			plan.preview.Issues = append(plan.preview.Issues, rel+": unsafe path: "+serr.Error())
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			plan.preview.Issues = append(plan.preview.Issues, rel+": read: "+rerr.Error())
			return nil
		}
		plan.preview.NotesScanned++
		block, _, perr := render.ParseManagementBlock(string(data))
		if perr != nil {
			plan.preview.Issues = append(plan.preview.Issues, rel+": "+perr.Error())
			return nil
		}
		parsed, prerr := render.ParseRawNote(string(data))
		if prerr != nil {
			plan.preview.Issues = append(plan.preview.Issues, rel+": "+prerr.Error())
			return nil
		}
		if block.RawPath != rel {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: block raw_path %q does not match note path", rel, block.RawPath))
			return nil
		}
		plan.preview.ValidNotes++
		noteEntries = append(noteEntries, struct {
			rel    string
			block  *render.ManagementBlock
			parsed *render.ParsedRawNote
			hash   string
		}{rel, block, parsed, sha256Hex(data)})
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, os.ErrNotExist) {
		return nil, walkErr
	}
	sort.Slice(noteEntries, func(i, j int) bool { return noteEntries[i].rel < noteEntries[j].rel })
	// Notes are the read-only authority for rebuilding; validate fork parents
	// against note metadata rather than the index being rebuilt.
	noteKeys := map[string][]int{}
	for i, ne := range noteEntries {
		noteKeys[sourceKey(ne.block.Agent, ne.block.SourceID)] = append(noteKeys[sourceKey(ne.block.Agent, ne.block.SourceID)], i)
	}
	validateForkParent := func(g *store.ForkGrant, childAgent string) error {
		pa, ps := splitSessionParent(g.ParentSession, childAgent)
		idxs := noteKeys[sourceKey(pa, ps)]
		if len(idxs) != 1 {
			return fmt.Errorf("parent session %s/%s must have exactly one valid note (found %d)", pa, ps, len(idxs))
		}
		pb := noteEntries[idxs[0]].block
		if pb.SourceKind != string(model.KindMain) {
			return fmt.Errorf("parent session %s/%s note is %q, not main", pa, ps, pb.SourceKind)
		}
		return nil
	}
	for _, ne := range noteEntries {
		b := ne.block
		key := sourceKey(b.Agent, b.SourceID)
		if prev, ok := seenSource[key]; ok {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: duplicate session %s/%s (also %s); withheld", ne.rel, b.Agent, b.SourceID, prev))
			plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
			continue
		}
		seenSource[key] = ne.rel
		ref, ok := refs[key]
		if !ok {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: source %s/%s not present in read-only inventory; withheld", ne.rel, b.Agent, b.SourceID))
			plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
			continue
		}
		kind := b.SourceKind
		if kind == "" {
			kind = string(model.KindMain)
		}
		if string(ref.SourceKind) != kind {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: source kind %q does not match inventory %q; withheld", ne.rel, kind, ref.SourceKind))
			plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
			continue
		}
		exclude := 0
		var forkGrant *store.ForkGrant
		if ref.SourceKind == model.KindFork {
			// Fork authorization is local-only. A note cannot create a grant;
			// only an already preserved local grant can reconcile fork metadata.
			g, gerr := a.Store.GetForkGrant(ref.Agent, ref.SourceID)
			if gerr != nil {
				plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: fork has no preserved local grant; withheld until re-granted (%v)", ne.rel, gerr))
				plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
				continue
			}
			if g.ExcludedCount < 0 {
				plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: invalid fork grant; withheld", ne.rel))
				plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
				continue
			}
			exclude = g.ExcludedCount
			forkGrant = g
		}
		if ref.SourceKind == model.KindFork {
			if err := validateForkParent(forkGrant, b.Agent); err != nil {
				plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: fork parent not available/unambiguous; withheld (%v)", ne.rel, err))
				plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
				continue
			}
		}
		ps, perr := a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: false, ExcludeMessages: exclude})
		if perr != nil {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: read-only source prepare failed: %v; withheld", ne.rel, perr))
			plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
			continue
		}
		if b.SourceHash == "" || ps.SourceHash != b.SourceHash {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: note source_hash does not match current source snapshot; withheld (run scan review)", ne.rel))
			plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
			continue
		}
		if len(ne.parsed.Messages) != len(b.Messages) {
			plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("%s: message count mismatch; withheld", ne.rel))
			plan.preview.Withheld = append(plan.preview.Withheld, ne.rel)
			continue
		}
		msgs := make([]store.Message, 0, len(b.Messages))
		for i, bm := range b.Messages {
			pm := ne.parsed.Messages[i]
			msgs = append(msgs, store.Message{
				MessageID:    bm.ID,
				Seq:          i + 1,
				Role:         pm.Role,
				Time:         bm.Time,
				RedactedText: pm.Text,
				Digest:       bm.Digest,
				Anchor:       bm.Anchor,
			})
		}
		ex, hadExisting := existingByKey[key]
		noteHash := ne.hash
		status := store.StatusArchived
		approvedAt := ""
		if hadExisting && ex.Status == store.StatusApprovedHistory && ex.SourceHash == b.SourceHash {
			if ok, herr := a.Store.HasApproval(ex.ID, b.SourceHash); herr == nil && ok {
				status = store.StatusApprovedHistory
				approvedAt = ex.ApprovedAt
			}
		}
		started := b.StartedAt
		if started == "" {
			started = ex.StartedAt
		}
		baseline := ex.BaselineAt
		if baseline == "" {
			if v, ok, _ := a.Store.GetMeta("baseline_at"); ok {
				baseline = v
			}
		}
		sess := store.Session{
			ID: ex.ID, Agent: b.Agent, SourceID: b.SourceID, SourcePath: ref.SourcePath,
			SourceKind: kind, Project: b.Project, Title: b.Title, StartedAt: started,
			RawPath: ne.rel, Status: status, SourceHash: b.SourceHash, NoteHash: noteHash,
			BaselineAt: baseline, ApprovedAt: approvedAt,
			OriginDeviceID: b.OriginDeviceID, OwnerDeviceID: b.OwnerDeviceID,
			OwnerInstallID: b.OwnerInstallID, OwnerEpoch: b.OwnerEpoch,
			Timezone: b.Timezone, ParentSession: b.ParentSession,
			RulesVersion: b.RulesVersion, RulesHash: b.RulesHash,
		}
		item := store.RebuiltSession{Session: sess, Messages: msgs}
		for _, ov := range b.MessageOverrides {
			item.Overrides = append(item.Overrides, store.Override{SessionID: ex.ID, MessageID: ov.MessageID, Action: ov.Action, Reason: ov.Reason})
		}
		for _, c := range b.Concepts {
			if !c.Manual || !c.Locked {
				continue
			}
			action := "include"
			if c.Excluded {
				action = "exclude"
			}
			item.Decisions = append(item.Decisions, store.ConceptDecision{SessionID: ex.ID, ConceptID: c.ConceptID, Action: action, Reason: c.Reason})
		}
		plan.items = append(plan.items, item)
		plan.preview.Reconciled++
		if !hadExisting {
			plan.preview.NewSessions++
		} else if ex.SourceHash != sess.SourceHash || ex.RawPath != sess.RawPath || ex.Status != sess.Status || ex.Title != sess.Title || ex.Project != sess.Project || ex.NoteHash != sess.NoteHash {
			plan.preview.ChangedSessions++
		}
	}
	plan.preview.ExistingSessions = len(existingList)
	builtKeys := map[string]bool{}
	for _, it := range plan.items {
		builtKeys[sourceKey(it.Session.Agent, it.Session.SourceID)] = true
	}
	for k := range existingByKey {
		if !builtKeys[k] {
			plan.preview.RemovedSessions++
		}
	}
	// Preserve still-present managed files other than raw notes; raw notes are
	// rebuilt from actual note bytes. Never trust block.Managed as authority.
	oldManaged, err := a.Store.ListManagedFiles()
	if err != nil {
		return nil, err
	}
	rawPrefix := strings.TrimSuffix(a.Cfg.RawSessionsDir, "/") + "/"
	managedSeen := map[string]bool{}
	for p, _ := range oldManaged {
		if strings.HasPrefix(p, rawPrefix) {
			continue
		}
		full, serr := a.safeVaultPath(p)
		if serr != nil {
			continue
		}
		data, rerr := os.ReadFile(full)
		if rerr != nil {
			continue
		}
		plan.managed = append(plan.managed, store.RebuiltManaged{Path: p, Kind: "managed", Hash: sha256Hex(data)})
		managedSeen[p] = true
	}
	for _, it := range plan.items {
		plan.managed = append(plan.managed, store.RebuiltManaged{Path: it.Session.RawPath, Kind: "raw", SessionID: it.Session.ID, Hash: it.Session.NoteHash})
		managedSeen[it.Session.RawPath] = true
	}
	plan.preview.ManagedFiles = len(plan.managed)
	if latest, lerr := a.Store.LatestGitTxn(); lerr == nil && latest != nil && latest.Status == "pending" {
		plan.preview.PendingGitTxn = latest.ID
		plan.preview.Issues = append(plan.preview.Issues, fmt.Sprintf("unfinished git transaction #%d is preserved as unknown pending ownership and blocks automatic publication; review before syncing", latest.ID))
	}
	if len(plan.preview.Issues) == 0 {
		plan.preview.Issues = nil
	}
	if len(plan.preview.Withheld) == 0 {
		plan.preview.Withheld = nil
	}
	sort.Strings(plan.preview.Issues)
	return plan, nil
}

// RebuildPreview compares managed raw notes and read-only sources against the
// derived index without writing notes, database rows or Git history.
func (a *App) RebuildPreview(backupPath string) (*RebuildPreview, error) {
	p, err := a.rebuildPlan(backupPath)
	if err != nil {
		return nil, err
	}
	return &p.preview, nil
}

// Rebuild replaces the derived index after an automatic local database backup.
// Notes are never modified; local-only tables and authority remain intact.
func (a *App) Rebuild(confirm bool, backupPath string) (*RebuildPreview, error) {
	if !confirm {
		return a.RebuildPreview(backupPath)
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	if strings.TrimSpace(backupPath) == "" {
		backupPath = a.stateDBPath() + ".backup-" + a.now().Format("20060102T150405Z")
	}
	plan, err := a.rebuildPlan(backupPath)
	if err != nil {
		return nil, err
	}
	if plan.preview.PendingGitTxn != 0 {
		return nil, fmt.Errorf("rebuild blocked: unfinished git transaction #%d must be reviewed/recovered first", plan.preview.PendingGitTxn)
	}
	if err := a.Store.BackupTo(backupPath); err != nil {
		return nil, fmt.Errorf("backup before rebuild: %w", err)
	}
	if err := a.Store.ReplaceDerivedIndex(plan.items, plan.managed); err != nil {
		return nil, fmt.Errorf("replace derived index (backup retained at %s): %w", backupPath, err)
	}
	plan.preview.Preview = false
	return &plan.preview, nil
}
