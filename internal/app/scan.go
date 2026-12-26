package app

import (
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/source"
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
	Conflicts           int            `json:"conflicts"`
	SkippedKinds        map[string]int `json:"skipped_kinds,omitempty"`
	ProjectNotesChanged []string       `json:"project_notes_changed,omitempty"`
	Issues              []ScanIssue    `json:"issues,omitempty"`
}

func (r *ScanResult) addIssue(agent, sourceID, path, msg string) {
	r.Issues = append(r.Issues, ScanIssue{Agent: agent, SourceID: sourceID, Path: path, Message: msg})
}

func (r *ScanResult) mergeInventoryIssues(issues []model.Issue) {
	for _, is := range issues {
		r.addIssue(is.Agent, "", is.Path, is.Error)
	}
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

// Scan processes main sessions. With Preview=true it performs no database,
// vault or network writes. Otherwise new trusted sessions are archived,
// changed managed sessions are updated, and history sessions stay pending.
func (a *App) Scan(preview bool) (*ScanResult, error) {
	excluded := map[string]bool{}
	if a.Store != nil {
		var err error
		excluded, err = a.Store.ListBlacklistedPaths()
		if err != nil {
			return nil, err
		}
	}
	inv := source.ScanInventoryWithOptions(source.ScanOptions{
		PiRoot:        a.Cfg.Sources.PiRoot,
		DshHomes:      a.Cfg.Sources.DshRoots(),
		ExcludedPaths: excluded,
	})
	res := &ScanResult{
		Preview:      preview,
		Scanned:      len(inv.All()),
		Blacklisted:  inv.SkippedBlacklisted,
		SkippedKinds: map[string]int{},
	}
	res.mergeInventoryIssues(inv.Issues)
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
	mainKeys := map[string]bool{}
	for _, ref := range uniqueMain {
		mainKeys[sourceKey(ref.Agent, ref.SourceID)] = true
	}
	res.Main = len(uniqueMain)
	res.DuplicatesResolved = len(duplicates)
	for _, ref := range uniqueMain {
		ps, err := a.Prepare(ref)
		if err != nil {
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "parse/redact failed: "+err.Error())
			continue
		}
		if len(ps.Messages) == 0 {
			res.SkippedEmpty++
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
		rawPath := ""
		if existing != nil {
			rawPath = existing.RawPath
		}
		if rawPath == "" {
			rawPath = a.rawPathFor(ps)
		}
		if preview {
			if cerr := a.checkNoteWritable(rawPath); cerr != nil {
				res.Conflicts++
				res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, "would conflict: "+cerr.Error())
				continue
			}
			if existing == nil || existing.RawPath == "" || existing.Status == store.StatusPendingHistory {
				res.Archived++
			} else if ps.SourceHash != existing.SourceHash || existing.Project != projectName {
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
			id, err := a.Store.InsertSession(sess)
			if err != nil {
				return nil, fmt.Errorf("insert session %s/%s: %w", ref.Agent, ref.SourceID, err)
			}
			sess.ID = id
			if err := a.Store.SaveMessages(id, storeRoleMessages(ps)); err != nil {
				return nil, err
			}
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
		oldProject := existing.Project
		projectChanged := oldProject != projectName
		sourceChanged := ps.SourceHash != existing.SourceHash
		wasPending := existing.Status == store.StatusPendingHistory || existing.RawPath == ""
		if existing.RawPath == "" {
			existing.RawPath = rawPath
		}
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
		}
		if !wasPending && !sourceChanged && !projectChanged {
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
		outcome, rerr := a.renderAndWriteSession(existing, ps)
		if rerr != nil {
			res.Conflicts++
			res.addIssue(ref.Agent, ref.SourceID, ref.SourcePath, rerr.Error())
			continue
		}
		if err := a.Store.SaveMessages(existing.ID, storeRoleMessages(ps)); err != nil {
			return nil, err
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
	return res, nil
}
