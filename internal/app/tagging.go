package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/store"
	"github.com/flyhigao/session2obesidian/internal/tagging"
	"github.com/flyhigao/session2obesidian/internal/taxonomy"
)

// TaxonomySyncSummary reports one external library synchronization.
type TaxonomySyncSummary struct {
	Version         string         `json:"version"`
	Counts          map[string]int `json:"counts"`
	TaxonomyVersion string         `json:"taxonomy_version"`
	TaxonomySHA256  string         `json:"taxonomy_sha256"`
	ExploreSHA256   string         `json:"explore_sha256"`
	DownloadedAt    string         `json:"downloaded_at"`
	Warnings        []string       `json:"warnings,omitempty"`
}

// RetagResult reports an explicit tag rebuild and note re-render.
type RetagResult struct {
	SessionID          int64                   `json:"session_id"`
	Agent              string                  `json:"agent"`
	SourceID           string                  `json:"source_id"`
	RawPath            string                  `json:"raw_path"`
	Tags               []store.SessionTechTag  `json:"tags,omitempty"`
	Changed            bool                    `json:"changed"`
	ProjectNotePath    string                  `json:"project_note_path,omitempty"`
	ProjectNoteChanged bool                    `json:"project_note_changed,omitempty"`
	Generation         *tagging.GenerateResult `json:"generation,omitempty"`
}

// SyncTaxonomy downloads the configured taxonomy sources and atomically
// replaces the stored library. It is safe to call repeatedly.
func (a *App) SyncTaxonomy(ctx context.Context) (*TaxonomySyncSummary, error) {
	if a == nil || a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	if a.Cfg == nil {
		return nil, errors.New("config is not available")
	}
	tc := a.Cfg.Taxonomy
	res, err := taxonomy.Sync(ctx, taxonomy.Options{
		TechTaxonomyURL:     tc.TechTaxonomyURL,
		TechTaxonomyRelease: tc.TechTaxonomyRelease,
		GitHubExploreURL:    tc.GitHubExploreURL,
		GitHubExploreRef:    tc.GitHubExploreRef,
		Client:              &http.Client{Timeout: 90 * time.Second},
	})
	if err != nil {
		return nil, err
	}
	if err := a.Store.ReplaceTechTaxonomy(res.Entries, res.Version, res.Counts, res.DownloadedAt); err != nil {
		return nil, err
	}
	return &TaxonomySyncSummary{
		Version:         res.Version,
		Counts:          res.Counts,
		TaxonomyVersion: res.TaxonomyVersion,
		TaxonomySHA256:  res.TaxonomySHA256,
		ExploreSHA256:   res.ExploreSHA256,
		DownloadedAt:    res.DownloadedAt,
		Warnings:        res.Warnings,
	}, nil
}

func (a *App) tagger() *tagging.Tagger {
	if a == nil || a.Store == nil || a.Cfg == nil {
		return nil
	}
	return tagging.New(a.Store, a.Cfg.Taxonomy, a.Cfg.TitleModel, tagging.Options{})
}

func (a *App) tagsNeedGeneration(sess *store.Session, sourceHash string) bool {
	if a == nil || a.Cfg == nil || !a.Cfg.Taxonomy.Enabled || a.Store == nil || sess == nil {
		return false
	}
	tg := a.tagger()
	if tg == nil {
		return false
	}
	needs, err := tg.NeedsGeneration(sess.ID, sourceHash)
	if err != nil {
		return true
	}
	return needs
}

func (a *App) ensureSessionTags(ctx context.Context, sess *store.Session, sourceHash string, force bool) (*tagging.GenerateResult, error) {
	if a == nil || a.Cfg == nil || !a.Cfg.Taxonomy.Enabled {
		return nil, nil
	}
	tg := a.tagger()
	if tg == nil {
		return nil, errors.New("tagging store is not available")
	}
	res, err := tg.Generate(ctx, sess.ID, sourceHash, force)
	if err != nil {
		return res, err
	}
	return res, nil
}

func (a *App) preparedSessionFromStore(sess *store.Session) (*PreparedSession, error) {
	stored, err := a.Store.ListMessages(sess.ID)
	if err != nil {
		return nil, err
	}
	msgs := make([]PreparedMessage, 0, len(stored))
	for _, m := range stored {
		msgs = append(msgs, PreparedMessage{
			ID:           m.MessageID,
			Role:         m.Role,
			Time:         parseStoredTime(m.Time),
			RedactedText: m.RedactedText,
			Digest:       m.Digest,
			Anchor:       m.Anchor,
		})
	}
	ref := sessionRefFromStore(sess)
	ps := &PreparedSession{
		Ref:        ref,
		Messages:   msgs,
		SourceHash: sess.SourceHash,
		Title:      sess.Title,
	}
	return ps, nil
}

// RebuildSessionTags explicitly regenerates tags for one stored session and
// re-renders its managed raw note. force=true bypasses the generation cache
// check for matching inputs but still reuses validated per-chunk LLM cache.
func (a *App) RebuildSessionTags(ctx context.Context, key string, force bool) (*RetagResult, error) {
	if a == nil || a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	sess, err := a.Store.ResolveSession(key)
	if err != nil {
		return nil, err
	}
	return a.rebuildSessionTags(ctx, sess, force)
}

// RebuildSessionTagsByID is the internal-id variant used by batch rebuilds.
func (a *App) RebuildSessionTagsByID(ctx context.Context, id int64, force bool) (*RetagResult, error) {
	if a == nil || a.Store == nil {
		return nil, errors.New("state database not found; run `s2o init` first")
	}
	sess, err := a.Store.GetSessionByID(id)
	if err != nil {
		return nil, err
	}
	return a.rebuildSessionTags(ctx, sess, force)
}

func (a *App) rebuildSessionTags(ctx context.Context, sess *store.Session, force bool) (*RetagResult, error) {
	if a.Cfg == nil || !a.Cfg.Taxonomy.Enabled {
		return nil, errors.New("taxonomy is not enabled in config")
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return nil, err
	}
	defer locks.Release()
	if strings.TrimSpace(sess.RawPath) == "" {
		return nil, fmt.Errorf("session %d has no raw note path; run a scan first", sess.ID)
	}
	if sess.Project == "" {
		return nil, fmt.Errorf("session %d has no project; run a scan first", sess.ID)
	}
	gen, err := a.ensureSessionTags(ctx, sess, sess.SourceHash, force)
	res := &RetagResult{
		SessionID:  sess.ID,
		Agent:      sess.Agent,
		SourceID:   sess.SourceID,
		RawPath:    sess.RawPath,
		Generation: gen,
	}
	if gen != nil {
		res.Tags = gen.Tags
	}
	if err != nil {
		return res, err
	}
	ps, err := a.preparedSessionFromStore(sess)
	if err != nil {
		return res, err
	}
	if cerr := a.checkNoteWritable(sess.RawPath); cerr != nil {
		return res, cerr
	}
	a.initSessionOwnership(sess, &ps.Ref)
	outcome, err := a.renderAndWriteSession(sess, ps)
	if err != nil {
		return res, err
	}
	res.Changed = outcome.Changed
	sess.NoteHash = outcome.ContentHash
	if err := a.Store.UpdateSession(sess); err != nil {
		return res, err
	}
	rel, changed, perr := a.RebuildProjectNote(sess.Project)
	if perr != nil {
		return res, perr
	}
	res.ProjectNotePath = rel
	res.ProjectNoteChanged = changed
	return res, nil
}
