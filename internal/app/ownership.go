package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/store"
)

const installIDFile = "install_id"

func ensureInstallID(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = config.ConfigDir()
		if err != nil {
			return "", err
		}
	}
	path := filepath.Join(dir, installIDFile)
	if b, err := os.ReadFile(path); err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := hex.EncodeToString(buf)
	tmp, err := os.CreateTemp(dir, ".install_id-*.tmp")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.WriteString(id + "\n"); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(name, path); err != nil {
		return "", err
	}
	return id, nil
}

func readInstallID(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = config.ConfigDir()
		if err != nil {
			return "", err
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, installIDFile))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func (a *App) deviceID() string {
	if a != nil && a.Cfg != nil && strings.TrimSpace(a.Cfg.DeviceID) != "" {
		return strings.TrimSpace(a.Cfg.DeviceID)
	}
	if a != nil && a.Cfg != nil && strings.TrimSpace(a.Cfg.DeviceName) != "" {
		return strings.TrimSpace(a.Cfg.DeviceName)
	}
	return "device"
}

func (a *App) rulesVersion() string {
	if e := a.rulesEngine(); e != nil {
		return e.Version()
	}
	return "1"
}

func (a *App) rulesHash() string {
	if e := a.rulesEngine(); e != nil {
		return e.Hash()
	}
	return ""
}

func (a *App) vocabHash() string {
	if len(a.VocabRaw) == 0 {
		return ""
	}
	sum := sha256.Sum256(a.VocabRaw)
	return hex.EncodeToString(sum[:])
}

// initSessionOwnership fills persistent ownership metadata for new sessions and
// migrates legacy sessions that predate the ownership fields.
func (a *App) initSessionOwnership(sess *store.Session, ref *model.SessionRef) {
	if sess == nil {
		return
	}
	dev := a.deviceID()
	if sess.OriginDeviceID == "" {
		sess.OriginDeviceID = dev
	}
	if sess.OwnerDeviceID == "" {
		sess.OwnerDeviceID = dev
	}
	if sess.OwnerInstallID == "" {
		sess.OwnerInstallID = a.installID()
	}
	if sess.OwnerEpoch <= 0 {
		sess.OwnerEpoch = 1
	}
	if sess.Timezone == "" && a.Cfg != nil {
		sess.Timezone = a.Cfg.Timezone
	}
	if sess.RulesVersion == "" {
		sess.RulesVersion = a.rulesVersion()
	}
	if sess.RulesHash == "" {
		sess.RulesHash = a.rulesHash()
	}
	if sess.ParentSession == "" && ref != nil {
		sess.ParentSession = ref.ParentSession
	}
}

func (a *App) managementMatchesSession(sess *store.Session, block *render.ManagementBlock) error {
	if block == nil {
		return nil
	}
	if sess.Agent != "" && block.Agent != sess.Agent {
		return fmt.Errorf("management agent %q does not match session agent %q", block.Agent, sess.Agent)
	}
	if sess.SourceID != "" && block.SourceID != sess.SourceID {
		return fmt.Errorf("management source_id %q does not match session source_id %q", block.SourceID, sess.SourceID)
	}
	if sess.RawPath != "" && block.RawPath != sess.RawPath {
		return fmt.Errorf("management raw_path %q does not match note path %q", block.RawPath, sess.RawPath)
	}
	if sess.OriginDeviceID != "" && block.OriginDeviceID != sess.OriginDeviceID {
		return fmt.Errorf("management origin device %q does not match stored origin %q", block.OriginDeviceID, sess.OriginDeviceID)
	}
	if block.MinWriterVersion > render.ManagementVersion {
		return fmt.Errorf("%w: min_writer_version %d > %d", render.ErrManagementReadOnly, block.MinWriterVersion, render.ManagementVersion)
	}
	return nil
}

func (a *App) noteBlock(relPath string) (*render.ManagementBlock, bool, error) {
	full, err := a.safeVaultPath(relPath)
	if err != nil {
		return nil, false, err
	}
	data, err := os.ReadFile(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	block, _, perr := render.ParseManagementBlock(string(data))
	if perr == nil {
		return block, true, nil
	}
	if errors.Is(perr, render.ErrManagementMissing) {
		return nil, true, perr
	}
	return nil, true, perr
}

// checkOwnershipForWrite validates that the note being updated is either new,
// a legacy managed note owned by this database, or a v2 note owned by this
// installation at the expected epoch. It also adopts a newer matching epoch
// from a remote note (for example after pulling a transfer).
func (a *App) checkOwnershipForWrite(sess *store.Session, relPath string) (*render.ManagementBlock, bool, error) {
	block, exists, err := a.noteBlock(relPath)
	if !exists {
		return nil, false, nil
	}
	if errors.Is(err, render.ErrManagementMissing) {
		// Legacy P0 notes can be upgraded only when the database still proves
		// they are unmodified managed output.
		if a.Store == nil || sess == nil || sess.ID == 0 {
			return nil, false, &ConflictError{Path: relPath, Reason: "management block missing on existing file"}
		}
		managedHash, _, managed, merr := a.Store.GetManagedFile(relPath)
		if merr != nil {
			return nil, false, merr
		}
		full, _ := a.safeVaultPath(relPath)
		data, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil, false, rerr
		}
		if !managed || store.FileSHA256(data) != managedHash {
			return nil, false, &ConflictError{Path: relPath, Reason: "management block missing and file is not proven unmodified managed output"}
		}
		return nil, true, nil
	}
	if err != nil {
		return nil, false, &ConflictError{Path: relPath, Reason: "management block: " + err.Error()}
	}
	if sess != nil {
		if merr := a.managementMatchesSession(sess, block); merr != nil {
			return nil, false, &ConflictError{Path: relPath, Reason: merr.Error()}
		}
		// If the note carries a newer epoch owned by this installation, adopt it
		// only when the stored session is older/empty.
		if block.OwnerDeviceID == a.deviceID() && block.OwnerInstallID == a.installID() &&
			block.OwnerEpoch >= sess.OwnerEpoch {
			if sess.OriginDeviceID == "" {
				sess.OriginDeviceID = block.OriginDeviceID
			}
			if sess.OwnerEpoch == 0 || block.OwnerEpoch > sess.OwnerEpoch {
				sess.OwnerDeviceID = block.OwnerDeviceID
				sess.OwnerInstallID = block.OwnerInstallID
				sess.OwnerEpoch = block.OwnerEpoch
			}
			if sess.Timezone == "" {
				sess.Timezone = block.Timezone
			}
			if sess.RulesVersion == "" {
				sess.RulesVersion = block.RulesVersion
			}
			if sess.ParentSession == "" {
				sess.ParentSession = block.ParentSession
			}
		}
	}
	if block.OwnerDeviceID != a.deviceID() || block.OwnerInstallID != a.installID() {
		return nil, false, &ConflictError{Path: relPath, Reason: fmt.Sprintf("read-only: owned by device %s install %s (epoch %d)", block.OwnerDeviceID, block.OwnerInstallID, block.OwnerEpoch)}
	}
	if sess != nil && sess.OwnerEpoch > 0 && block.OwnerEpoch != sess.OwnerEpoch {
		return nil, false, &ConflictError{Path: relPath, Reason: fmt.Sprintf("read-only: owner epoch mismatch (note %d, index %d)", block.OwnerEpoch, sess.OwnerEpoch)}
	}
	return block, false, nil
}

func (a *App) buildManagementBlock(sess *store.Session, ps *PreparedSession, msgs []model.Message, matches []knowledge.Match, overrides []store.Override, decisions []store.ConceptDecision) (*render.ManagementBlock, error) {
	if sess == nil || ps == nil {
		return nil, errors.New("nil session or prepared session")
	}
	preparedByID := map[string]PreparedMessage{}
	for _, pm := range ps.Messages {
		preparedByID[pm.ID] = pm
	}
	block := &render.ManagementBlock{
		Version:          render.ManagementVersion,
		MinWriterVersion: render.ManagementMinWriter,
		OriginDeviceID:   sess.OriginDeviceID,
		Agent:            sess.Agent,
		SourceID:         sess.SourceID,
		SourceKind:       sess.SourceKind,
		Project:          sess.Project,
		RawPath:          sess.RawPath,
		Timezone:         sess.Timezone,
		ParentSession:    sess.ParentSession,
		Title:            sess.Title,
		StartedAt:        sess.StartedAt,
		OwnerDeviceID:    sess.OwnerDeviceID,
		OwnerInstallID:   sess.OwnerInstallID,
		OwnerEpoch:       sess.OwnerEpoch,
		RulesVersion:     a.rulesVersion(),
		RulesHash:        a.rulesHash(),
		VocabVersion:     0,
		VocabHash:        a.vocabHash(),
		SourceHash:       ps.SourceHash,
	}
	if a.Vocab != nil {
		block.VocabVersion = a.Vocab.Version
	}
	if sess.ParentSession != "" {
		if err := a.fillParentNote(sess, block); err != nil {
			return nil, err
		}
	}
	for _, m := range msgs {
		pm, ok := preparedByID[m.ID]
		digest := pm.Digest
		if !ok || digest == "" {
			digest = render.RenderedTextDigest(m.Text)
		}
		mt := ""
		if !m.Time.IsZero() {
			mt = m.Time.UTC().Format(time.RFC3339)
		} else if ok && !pm.Time.IsZero() {
			mt = pm.Time.UTC().Format(time.RFC3339)
		}
		anchor := m.Anchor
		if anchor == "" && ok {
			anchor = pm.Anchor
		}
		block.Messages = append(block.Messages, render.ManagementMessage{
			ID:     m.ID,
			Role:   m.Role,
			Time:   mt,
			Digest: digest,
			Anchor: anchor,
		})
	}
	seenConcept := map[string]bool{}
	for _, m := range matches {
		seenConcept[m.Concept.ID] = true
		block.Concepts = append(block.Concepts, render.ManagementConcept{
			ConceptID: m.Concept.ID,
			Name:      m.Concept.Name,
			Target:    m.Concept.Target,
			Tag:       m.Concept.Tag,
			Evidence:  append([]string(nil), m.Evidence...),
		})
	}
	for _, d := range decisions {
		if seenConcept[d.ConceptID] {
			continue
		}
		seenConcept[d.ConceptID] = true
		block.Concepts = append(block.Concepts, render.ManagementConcept{
			ConceptID: d.ConceptID,
			Excluded:  d.Action == "exclude",
			Manual:    true,
			Locked:    true,
			Reason:    d.Reason,
		})
	}
	relations := knowledge.DetectRelations(msgs, a.Vocab, matches)
	relations = a.mergeApprovedRelations(sess, msgs, decisions, relations)
	for _, rm := range relations {
		block.Relations = append(block.Relations, render.ManagementRelation{
			RelationID:    rm.Relation.ID,
			Name:          rm.Relation.Name,
			SourceConcept: rm.Source.ID,
			TargetConcept: rm.Target.ID,
			Target:        rm.Target.Target,
			Projection:    rm.Relation.Projection,
			Evidence:      append([]string(nil), rm.Evidence...),
		})
	}
	for _, o := range overrides {
		block.MessageOverrides = append(block.MessageOverrides, render.ManagementOverride{
			MessageID: o.MessageID,
			Action:    o.Action,
			Reason:    o.Reason,
		})
	}
	// A raw session note has no vault-wide managed member list. Recording
	// revisions of unrelated notes would make every note depend on every
	// other note's latest edit and prevent idempotent re-rendering. Managed
	// region membership is therefore tracked only where a note actually has
	// a generated region (for example project index notes).
	return block, nil
}

func (a *App) fillParentNote(sess *store.Session, block *render.ManagementBlock) error {
	if a.Store == nil {
		return nil
	}
	parentAgent, parentSource := splitSessionParent(sess.ParentSession, sess.Agent)
	parent, err := a.Store.GetSessionBySource(parentAgent, parentSource)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	if parent.RawPath != "" && (parent.Status == store.StatusArchived || parent.Status == store.StatusApprovedHistory) {
		block.ParentNote = parent.RawPath
	}
	return nil
}

func splitSessionParent(parent, defaultAgent string) (string, string) {
	p := strings.TrimSpace(parent)
	if p == "" {
		return defaultAgent, ""
	}
	if i := strings.IndexByte(p, ':'); i > 0 && !strings.Contains(p[:i], "/") {
		return strings.ToLower(strings.TrimSpace(p[:i])), strings.TrimSpace(p[i+1:])
	}
	if i := strings.IndexByte(p, '/'); i > 0 && i < 16 {
		prefix := strings.ToLower(strings.TrimSpace(p[:i]))
		if prefix == "pi" || prefix == "dsh" {
			return prefix, strings.TrimSpace(p[i+1:])
		}
	}
	return defaultAgent, p
}

// validateAllManagementBlocks scans managed raw notes for malformed/unsupported
// blocks. It is used by status/preview diagnostics.
func (a *App) validateAllManagementBlocks() []string {
	managed, err := a.Store.ListManagedFiles()
	if err != nil {
		return nil
	}
	var issues []string
	for p := range managed {
		if !strings.HasSuffix(strings.ToLower(p), ".md") {
			continue
		}
		if !strings.HasPrefix(p, strings.TrimSuffix(a.Cfg.RawSessionsDir, "/")+"/") {
			continue
		}
		full, err := a.safeVaultPath(p)
		if err != nil {
			issues = append(issues, p+": "+err.Error())
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			issues = append(issues, p+": missing")
			continue
		}
		if _, _, err := render.ParseManagementBlock(string(b)); err != nil {
			issues = append(issues, p+": "+err.Error())
		}
	}
	sort.Strings(issues)
	return issues
}
