package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type ScanIssue struct {
	Agent    string `json:"agent,omitempty"`
	SourceID string `json:"source_id,omitempty"`
	Path     string `json:"path,omitempty"`
	Message  string `json:"message"`
}

type ScanResult struct {
	Preview             bool           `json:"preview"`
	BaselineAt          string         `json:"baseline_at,omitempty"`
	Scanned             int            `json:"scanned"`
	Main                int            `json:"main"`
	Archived            int            `json:"archived"`
	Updated             int            `json:"updated"`
	Unchanged           int            `json:"unchanged"`
	PendingHistory      int            `json:"pending_history"`
	DuplicatesResolved  int            `json:"duplicates_resolved"`
	Blacklisted         int            `json:"blacklisted"`
	SkippedEmpty        int            `json:"skipped_empty"`
	SkippedFewUserMsgs  int            `json:"skipped_few_user_messages"`
	Conflicts           int            `json:"conflicts"`
	SkippedKinds        map[string]int `json:"skipped_kinds,omitempty"`
	ProjectNotesChanged []string       `json:"project_notes_changed,omitempty"`
	Issues              []ScanIssue    `json:"issues,omitempty"`
	Scheduled           bool           `json:"scheduled,omitempty"`
	ActivityCounts      map[string]int `json:"activity_counts,omitempty"`
	WaitingActivity     int            `json:"waiting_activity,omitempty"`
	WaitingStrict       int            `json:"waiting_strict,omitempty"`
	ActivityReview      int            `json:"activity_review,omitempty"`
	RulesHits           int            `json:"rules_hits,omitempty"`
	RulesRetained       int            `json:"rules_retained,omitempty"`
	AutoPublish         *SyncResult    `json:"auto_publish,omitempty"`
	TagsGenerated       int            `json:"tags_generated,omitempty"`
	TagsFailed          int            `json:"tags_failed,omitempty"`
	TagLLMCalls         int            `json:"tag_llm_calls,omitempty"`
	TagCacheHits        int            `json:"tag_cache_hits,omitempty"`
}

// ScanOptions controls optional scan modes. P0 callers use the zero value
// (manual, immediate archiving). Scheduled mode applies closed/idle gating.
type ScanOptions struct {
	Scheduled bool
}

func (r *ScanResult) addIssue(agent, sourceID, path, msg string) {
	r.Issues = append(r.Issues, ScanIssue{Agent: agent, SourceID: sourceID, Path: path, Message: msg})
}

func (r *ScanResult) mergeInventoryIssues(issues []model.Issue) {
	for _, is := range issues {
		r.addIssue(is.Agent, "", is.Path, is.Error)
	}
}

// MinimumUserMessages is the minimum number of real user messages a session
// must contain before it is ingested into the state DB and vault.
const MinimumUserMessages = 3

func countPreparedUserMessages(msgs []PreparedMessage) int {
	n := 0
	for _, m := range msgs {
		if strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			n++
		}
	}
	return n
}

func countModelUserMessages(msgs []model.Message) int {
	n := 0
	for _, m := range msgs {
		if strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			n++
		}
	}
	return n
}

func isConflictErr(err error) bool {
	var ce *ConflictError
	return errors.As(err, &ce)
}

// checkNoteWritable verifies a managed target can be created/updated without
// overwriting user content. It is read-only and used by --preview.
func (a *App) checkNoteWritable(relPath string) error {
	full, err := a.safeVaultPath(relPath)
	if err != nil {
		return err
	}
	relSlash := relPath
	current, readErr := os.ReadFile(full)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if a.Store == nil {
		if exists {
			return &ConflictError{Path: relPath, Reason: "existing file is not tracked by s2o"}
		}
		return nil
	}
	managedHash, _, managed, err := a.Store.GetManagedFile(relSlash)
	if err != nil {
		return err
	}
	if exists {
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return &ConflictError{Path: relPath, Reason: "existing path is not a regular file"}
		}
		if !managed {
			return &ConflictError{Path: relPath, Reason: "existing file is not tracked by s2o"}
		}
		if store.FileSHA256(current) != managedHash {
			return &ConflictError{Path: relPath, Reason: "manual edits detected (file differs from last managed version)"}
		}
	} else if managed {
		return &ConflictError{Path: relPath, Reason: "managed note is missing from the vault"}
	}
	return nil
}

func (a *App) rawPathFor(ps *PreparedSession) string {
	return render.RawNoteRelPath(ps.Ref, a.Cfg.DeviceName, a.Loc, preparedStart(ps), a.Cfg.RawSessionsDir)
}

func (a *App) rawPathCandidatesFor(ps *PreparedSession) []string {
	return render.RawNoteRelPathCandidates(ps.Ref, a.Cfg.DeviceName, a.Loc, preparedStart(ps), a.Cfg.RawSessionsDir)
}

// allocateRawPath picks the first candidate path not owned by another session.
// Writability checks happen later in the normal render path so untracked files
// and manual edits remain conflicts (and new pending sessions are retained).
func (a *App) allocateRawPath(ps *PreparedSession, owners map[string]int64, selfID int64) (string, error) {
	candidates := a.rawPathCandidatesFor(ps)
	for _, candidate := range candidates {
		if owner, ok := owners[candidate]; ok {
			if selfID == 0 || owner != selfID {
				continue
			}
		}
		owners[candidate] = selfID
		return candidate, nil
	}
	return "", fmt.Errorf("no collision-free raw note path available (tried %d variants)", len(candidates))
}

// choosePathKeeper chooses which session keeps a raw path shared by multiple
// sessions. Prefer the session whose stored note hash matches the current file,
// then a session still present as main in the inventory, then the latest one.
func (a *App) choosePathKeeper(path string, group []store.Session, mainKeys map[string]bool) store.Session {
	diskHash := ""
	if full, err := a.safeVaultPath(path); err == nil {
		if b, err := os.ReadFile(full); err == nil {
			diskHash = store.FileSHA256(b)
		}
	}
	managedHash := ""
	if a.Store != nil {
		if h, _, ok, err := a.Store.GetManagedFile(path); err == nil && ok {
			managedHash = h
		}
	}
	hashRank := func(sess store.Session) int {
		if diskHash != "" && sess.NoteHash == diskHash {
			return 2
		}
		if managedHash != "" && sess.NoteHash == managedHash {
			return 1
		}
		return 0
	}
	better := func(candidate, best store.Session) bool {
		cr, br := hashRank(candidate), hashRank(best)
		if cr != br {
			return cr > br
		}
		cm, bm := mainKeys[sourceKey(candidate.Agent, candidate.SourceID)], mainKeys[sourceKey(best.Agent, best.SourceID)]
		if cm != bm {
			return cm
		}
		if candidate.UpdatedAt != best.UpdatedAt {
			return candidate.UpdatedAt > best.UpdatedAt
		}
		return candidate.ID > best.ID
	}
	best := group[0]
	for _, candidate := range group[1:] {
		if better(candidate, best) {
			best = candidate
		}
	}
	return best
}

func (a *App) sessionProject(ref model.SessionRef, existing *store.Session) (string, bool) {
	if p, ok := a.Cfg.FindProject(ref.Cwd); ok {
		return p.Name, true
	}
	if existing != nil && existing.Project != "" {
		if _, ok := a.projectByName(existing.Project); ok {
			return existing.Project, true
		}
	}
	return "", false
}

// Scan processes main sessions in the P0 manual mode. With Preview=true it
// performs no database, vault or network writes.
func (a *App) Scan(preview bool) (*ScanResult, error) {
	return a.ScanWithOptions(preview, ScanOptions{})
}

// ScanWithOptions processes main sessions. With Preview=true it performs no
// database, vault or network writes. In manual mode trusted sessions are
// archived immediately; in Scheduled mode closed/idle activity gating applies.
func (a *App) ScanWithOptions(preview bool, opts ScanOptions) (*ScanResult, error) {
	if !preview {
		locks, err := a.acquireTaskLocks()
		if err != nil {
			return nil, err
		}
		defer locks.Release()
	}
	scheduled := opts.Scheduled
	excluded := map[string]bool{}
	if a.Store != nil {
		var err error
		excluded, err = a.Store.ListBlacklistedPaths()
		if err != nil {
			return nil, err
		}
	}
	inv := a.inventory(excluded)
	res := &ScanResult{
		Preview:        preview,
		Scanned:        len(inv.All()),
		Blacklisted:    inv.SkippedBlacklisted,
		SkippedKinds:   map[string]int{},
		Scheduled:      scheduled,
		ActivityCounts: map[string]int{},
	}
	res.mergeInventoryIssues(inv.Issues)
	tagSession := func(ref model.SessionRef, sess *store.Session, sourceHash string) {
		if preview || sess == nil || a.Store == nil {
			return
		}
		tagRes, terr := a.ensureSessionTags(context.Background(), sess, sourceHash, false)
		if terr != nil {
			res.TagsFailed++
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "tags: "+terr.Error())
			return
		}
		if tagRes != nil && !tagRes.Skipped {
			res.TagsGenerated++
			res.TagLLMCalls += tagRes.LLMCalls
			res.TagCacheHits += tagRes.CacheHits
		}
	}
	for _, ref := range inv.All() {
		if ref.SourceKind != model.KindMain {
			res.SkippedKinds[string(ref.SourceKind)]++
		}
	}
	baselineAt := ""
	if a.Store != nil {
		if v, ok, err := a.Store.GetMeta("baseline_at"); err != nil {
			return nil, err
		} else if ok {
			baselineAt = v
		}
	}
	res.BaselineAt = baselineAt
	touchedProjects := map[string]bool{}

	mainRefs := make([]model.SessionRef, 0, len(inv.All()))
	for _, ref := range inv.All() {
		if ref.SourceKind == model.KindMain {
			mainRefs = append(mainRefs, ref)
		}
	}
	uniqueMain, duplicates := uniqueMainRefs(mainRefs)
	dupByKey := make(map[string]duplicateGroup, len(duplicates))
	for _, group := range duplicates {
		dupByKey[group.Key] = group
	}
	// Fork sources are excluded unless an explicit local grant exists. Grants
	// are validated against the parent index and the pinned inherited prefix
	// before a fork enters the same archive pipeline.
	forkByKey := map[string]model.SessionRef{}
	var forkOrder []string
	for _, ref := range inv.All() {
		if ref.SourceKind != model.KindFork {
			continue
		}
		k := sourceKey(ref.Agent, ref.SourceID)
		prev, ok := forkByKey[k]
		if !ok {
			forkOrder = append(forkOrder, k)
			forkByKey[k] = ref
			continue
		}
		if ref.UpdatedAt.After(prev.UpdatedAt) || (ref.UpdatedAt.Equal(prev.UpdatedAt) && ref.FormatVersion > prev.FormatVersion) {
			forkByKey[k] = ref
		}
	}
	forkGrants := map[string]*store.ForkGrant{}
	authorizedForks := []model.SessionRef{}
	for _, k := range forkOrder {
		ref := forkByKey[k]
		if dup, ok := dupByKey[k]; ok {
			ref = dup.Winner
		}
		g, gerr := a.forkGrantForScan(ref)
		if gerr != nil {
			if errors.Is(gerr, store.ErrNotFound) {
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "fork skipped: no explicit local fork grant")
			} else {
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "fork skipped: "+gerr.Error())
			}
			continue
		}
		forkGrants[k] = g
		authorizedForks = append(authorizedForks, ref)
		if res.SkippedKinds[string(model.KindFork)] > 0 {
			res.SkippedKinds[string(model.KindFork)]--
		}
	}
	workRefs := append(append([]model.SessionRef(nil), uniqueMain...), authorizedForks...)
	mainKeys := map[string]bool{}
	for _, ref := range workRefs {
		mainKeys[sourceKey(ref.Agent, ref.SourceID)] = true
	}
	res.Main = len(uniqueMain)
	res.DuplicatesResolved = len(duplicates)

	// Reserve existing raw paths before processing, and repair any historical
	// duplicate assignment (e.g. two distinct session ids sharing the first 8
	// short-id characters).
	allSessions := []store.Session{}
	if a.Store != nil {
		var err error
		allSessions, err = a.Store.ListSessions()
		if err != nil {
			return nil, err
		}
	}
	pathOwners := map[string]int64{}
	collisionLosers := map[int64]bool{}
	pathGroups := map[string][]store.Session{}
	for _, sess := range allSessions {
		if sess.RawPath != "" {
			pathGroups[sess.RawPath] = append(pathGroups[sess.RawPath], sess)
		}
	}
	for path, group := range pathGroups {
		if len(group) == 1 {
			pathOwners[path] = group[0].ID
			continue
		}
		keeper := a.choosePathKeeper(path, group, mainKeys)
		pathOwners[path] = keeper.ID
		for _, sess := range group {
			if sess.ID != keeper.ID {
				collisionLosers[sess.ID] = true
			}
		}
	}

	for _, ref := range workRefs {
		forkGrant := forkGrants[sourceKey(ref.Agent, ref.SourceID)]
		forkExclude := 0
		if forkGrant != nil {
			forkExclude = forkGrant.ExcludedCount
		}
		// Scheduled scans defer any title model call until activity gating says
		// this snapshot is actually eligible, so active sessions cost no model
		// calls and cannot consume a pending snapshot's generation quota.
		ps, err := a.PrepareWithOptions(ref, PrepareOptions{
			AllowTitleModel: !preview && !scheduled,
			MinUserMessages: MinimumUserMessages,
			ExcludeMessages: forkExclude,
		})
		if err != nil {
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "parse/redact failed: "+err.Error())
			continue
		}
		if forkGrant != nil {
			ps.Ref.ParentSession = forkGrant.ParentSession
		}
		if len(ps.Messages) == 0 {
			res.SkippedEmpty++
			continue
		}
		if countPreparedUserMessages(ps.Messages) < MinimumUserMessages {
			res.SkippedFewUserMsgs++
			continue
		}
		if dup, ok := dupByKey[sourceKey(ref.Agent, ref.SourceID)]; ok {
			if !preview && a.Store != nil {
				for _, loser := range dup.Losers {
					reason := fmt.Sprintf("older duplicate of %s/%s; kept %s", ref.Agent, ref.SourceID, ref.SourcePath)
					if err := a.Store.BlacklistSource(sourceBlacklistPath(loser), loser.Agent, loser.SourceID, reason); err != nil {
						res.addIssue(loser.Agent, loser.SourceID, loser.SourcePath, "blacklist duplicate failed: "+err.Error())
						continue
					}
					res.Blacklisted++
				}
			} else {
				res.Blacklisted += len(dup.Losers)
			}
		}
		var existing *store.Session
		if a.Store != nil {
			existing, err = a.Store.GetSessionBySource(ref.Agent, ref.SourceID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if errors.Is(err, store.ErrNotFound) {
				existing = nil
			}
		}
		projectName, hasProject := a.sessionProject(ref, existing)
		if !hasProject {
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "unclassified project: no configured project path matches session cwd; skipped")
			continue
		}
		if scheduled {
			var prevActivity *store.SessionActivity
			if a.Store != nil {
				prevActivity, err = a.Store.GetSessionActivity(ref.Agent, ref.SourceID)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					return nil, err
				}
				if errors.Is(err, store.ErrNotFound) {
					prevActivity = nil
				}
			}
			activity, decision := a.evaluateActivity(prevActivity, ref, ps, projectName, a.now())
			if !preview && a.Store != nil {
				if err := a.Store.UpsertSessionActivity(activity); err != nil {
					return nil, fmt.Errorf("update session activity %s/%s: %w", ref.Agent, ref.SourceID, err)
				}
			}
			res.ActivityCounts[activity.State]++
			if !decision.Ready {
				if decision.NeedsReview {
					res.ActivityReview++
					res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "activity review required: "+decision.Reason)
				} else if decision.StrictBlocked {
					res.WaitingStrict++
				} else {
					res.WaitingActivity++
				}
				if existing != nil && existing.Status == store.StatusArchived && existing.Project == projectName && ps.SourceHash == existing.SourceHash {
					res.Unchanged++
				}
				continue
			}
			if !preview && a.Cfg.TitleModel.Enabled() {
				withTitle, terr := a.PrepareWithOptions(ref, PrepareOptions{
					AllowTitleModel: true,
					MinUserMessages: MinimumUserMessages,
					ExcludeMessages: forkExclude,
				})
				if terr != nil {
					res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "prepare title failed: "+terr.Error())
					continue
				}
				ps = withTitle
			}
		}
		oldRawPath := ""
		if existing != nil {
			oldRawPath = existing.RawPath
		}
		// A changed redaction rules hash requires a read-only rescan first.
		// If the new rules would alter already published content, retain the
		// old note and block updates until the user reviews/rotates secrets.
		if existing != nil && existing.RulesHash != "" && existing.RulesHash != a.rulesHash() {
			if a.rulesChangeHits(existing, ps) {
				res.RulesHits++
				res.RulesRetained++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "redaction rules changed: existing note retained for review; rotate exposed credentials before publishing")
				continue
			}
		}
		rawPath := oldRawPath
		pathReassigned := false
		if existing == nil || oldRawPath == "" || collisionLosers[existing.ID] {
			selfID := int64(0)
			if existing != nil {
				selfID = existing.ID
			}
			allocated, aerr := a.allocateRawPath(ps, pathOwners, selfID)
			if aerr != nil {
				res.Conflicts++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, aerr.Error())
				continue
			}
			if existing != nil && oldRawPath != "" && oldRawPath != allocated {
				pathReassigned = true
			}
			rawPath = allocated
			if existing != nil {
				existing.RawPath = rawPath
			}
		}
		legacyNote := false
		if existing != nil {
			a.initSessionOwnership(existing, &ps.Ref)
			_, legacyNote, _ = a.checkOwnershipForWrite(existing, rawPath)
		}
		if preview {
			if cerr := a.checkNoteWritable(rawPath); cerr != nil {
				res.Conflicts++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "would conflict: "+cerr.Error())
				continue
			}
			if _, _, oerr := a.checkOwnershipForWrite(existing, rawPath); existing != nil && oerr != nil {
				res.Conflicts++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "would conflict: "+oerr.Error())
				continue
			}
			if existing == nil || oldRawPath == "" || existing.Status == store.StatusPendingHistory {
				res.Archived++
			} else if pathReassigned || ps.SourceHash != existing.SourceHash || existing.Project != projectName || legacyNote || existing.RulesHash != a.rulesHash() {
				res.Updated++
			} else {
				res.Unchanged++
			}
			continue
		}

		// Actual scan requires writable store.
		if a.Store == nil {
			return nil, errors.New("state database is not available")
		}
		if existing == nil {
			sess := store.Session{
				Agent:      ref.Agent,
				SourceID:   ref.SourceID,
				SourcePath: ref.SourcePath,
				SourceKind: string(ref.SourceKind),
				Project:    projectName,
				Title:      ps.Title,
				StartedAt:  formatSessionTime(preparedStart(ps)),
				RawPath:    rawPath,
				Status:     store.StatusPendingHistory,
				SourceHash: ps.SourceHash,
				BaselineAt: baselineAt,
			}
			a.initSessionOwnership(&sess, &ps.Ref)
			id, err := a.Store.InsertSession(sess)
			if err != nil {
				return nil, fmt.Errorf("insert session %s/%s: %w", ref.Agent, ref.SourceID, err)
			}
			sess.ID = id
			if err := a.Store.SaveMessages(id, storeRoleMessages(ps)); err != nil {
				return nil, err
			}
			tagSession(ref, &sess, ps.SourceHash)
			outcome, rerr := a.renderAndWriteSession(&sess, ps)
			if rerr != nil {
				res.Conflicts++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, rerr.Error())
				continue
			}
			sess.Status = store.StatusArchived
			sess.NoteHash = outcome.ContentHash
			if err := a.Store.UpdateSession(&sess); err != nil {
				return nil, err
			}
			res.Archived++
			touchedProjects[sess.Project] = true
			continue
		}

		// Existing session: compute metadata changes before persisting so a
		// conflict leaves the old state intact and retries on the next scan.
		a.initSessionOwnership(existing, &ps.Ref)
		if _, legacy, oerr := a.checkOwnershipForWrite(existing, existing.RawPath); oerr != nil {
			res.Conflicts++
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, oerr.Error())
			continue
		} else if legacy {
			legacyNote = true
		}
		oldProject := existing.Project
		projectChanged := oldProject != projectName
		sourceChanged := ps.SourceHash != existing.SourceHash
		wasPending := existing.Status == store.StatusPendingHistory || oldRawPath == ""
		newStarted := existing.StartedAt
		if newStarted == "" {
			newStarted = formatSessionTime(preparedStart(ps))
		}
		updateMetadata := func() {
			existing.SourcePath = ref.SourcePath
			existing.SourceKind = string(ref.SourceKind)
			existing.Title = ps.Title
			existing.Project = projectName
			existing.StartedAt = newStarted
			existing.RulesVersion = a.rulesVersion()
			existing.RulesHash = a.rulesHash()
		}
		tagsStale := a.tagsNeedGeneration(existing, ps.SourceHash)
		if !wasPending && !sourceChanged && !projectChanged && !pathReassigned && !legacyNote && existing.RulesHash == a.rulesHash() && !tagsStale {
			if cerr := a.checkNoteWritable(existing.RawPath); cerr != nil {
				res.Conflicts++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, cerr.Error())
				continue
			}
			updateMetadata()
			if err := a.Store.UpdateSession(existing); err != nil {
				return nil, err
			}
			res.Unchanged++
			touchedProjects[existing.Project] = true
			continue
		}
		if cerr := a.checkNoteWritable(existing.RawPath); cerr != nil {
			res.Conflicts++
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, cerr.Error())
			continue
		}
		updateMetadata()
		if err := a.Store.SaveMessages(existing.ID, storeRoleMessages(ps)); err != nil {
			return nil, err
		}
		tagSession(ref, existing, ps.SourceHash)
		outcome, rerr := a.renderAndWriteSession(existing, ps)
		if rerr != nil {
			res.Conflicts++
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, rerr.Error())
			continue
		}
		existing.Status = store.StatusArchived
		existing.SourceHash = ps.SourceHash
		existing.NoteHash = outcome.ContentHash
		if err := a.Store.UpdateSession(existing); err != nil {
			return nil, err
		}
		if wasPending {
			res.Archived++
		} else {
			res.Updated++
		}
		touchedProjects[existing.Project] = true
		if oldProject != "" && oldProject != existing.Project {
			touchedProjects[oldProject] = true
		}
	}

	if a.Store != nil {
		sessions, err := a.Store.ListSessions()
		if err != nil {
			return nil, err
		}
		for _, sess := range sessions {
			if !mainKeys[sourceKey(sess.Agent, sess.SourceID)] {
				res.addIssue(sess.Agent, sess.SourceID, sess.SourcePath, "source session is missing from inventory or changed kind; existing state and note retained for review")
			}
		}
	}

	if !preview {
		projects := make([]string, 0, len(touchedProjects))
		for name := range touchedProjects {
			projects = append(projects, name)
		}
		sort.Strings(projects)
		for _, name := range projects {
			rel, changed, err := a.RebuildProjectNote(name)
			if err != nil {
				res.Conflicts++
				res.addIssue("", "", rel, "project note: "+err.Error())
				continue
			}
			if changed {
				res.ProjectNotesChanged = append(res.ProjectNotesChanged, rel)
			}
		}
	}
	if !preview && a.Cfg.Git.AutoPublish && a.Store != nil {
		sr, serr := a.syncLocked(context.Background(), "auto_publish", "")
		if sr != nil {
			res.AutoPublish = sr
		}
		if serr != nil {
			msg := "auto publish: " + serr.Error()
			if !strings.Contains(serr.Error(), "no managed notes to sync") {
				res.addIssue("", "", "", msg)
			}
		}
	}
	return res, nil
}
