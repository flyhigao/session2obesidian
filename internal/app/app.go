package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/agentdump"
	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/redact"
	"github.com/flyhigao/session2obesidian/internal/render"
	"github.com/flyhigao/session2obesidian/internal/source"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type App struct {
	Cfg            *config.Config
	Store          *store.Store
	Vocab          *knowledge.Vocab
	VocabRaw       []byte
	Rules          *redact.Engine
	InstallID      string
	SourceRegistry *source.Registry
	Loc            *time.Location
	// Now is optional and used by tests to make activity/schedule decisions
	// deterministic. Nil means the current UTC time.
	Now func() time.Time

	dbPath    string
	ownsStore bool
}

func (a *App) now() time.Time {
	if a != nil && a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

type ConflictError struct {
	Path   string
	Reason string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("conflict for %s: %s", e.Path, e.Reason)
}

func ConfigPath(flagPath string) (string, error) {
	if strings.TrimSpace(flagPath) != "" {
		return filepath.Abs(flagPath)
	}
	if p := strings.TrimSpace(os.Getenv("S2O_CONFIG")); p != "" {
		return filepath.Abs(p)
	}
	return config.DefaultConfigPath()
}

func DBPath(cfg *config.Config) string {
	if p := strings.TrimSpace(os.Getenv("S2O_DB")); p != "" {
		abs, err := filepath.Abs(p)
		if err == nil {
			return abs
		}
		return filepath.Clean(p)
	}
	return config.DefaultDBPathIn(cfg.ConfigDir)
}

// Open loads config, vocabulary and database for normal read/write commands.
func Open(configPath string) (*App, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	return openWithConfig(cfg, false)
}

// OpenReadOnly loads config, vocabulary and a read-only database when present.
func OpenReadOnly(configPath string) (*App, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	return openWithConfig(cfg, true)
}

func openWithConfig(cfg *config.Config, ro bool) (*App, error) {
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone: %w", err)
	}
	vocab, raw, _, err := knowledge.Load(cfg.VocabPath)
	if err != nil {
		return nil, fmt.Errorf("load vocabulary %s: %w", cfg.VocabPath, err)
	}
	rules, err := redact.LoadEngine(cfg.RedactRulesPath)
	if err != nil {
		return nil, fmt.Errorf("load redaction rules: %w", err)
	}
	installID := ""
	if !ro {
		installID, err = ensureInstallID(cfg.ConfigDir)
		if err != nil {
			return nil, fmt.Errorf("initialize install id: %w", err)
		}
	} else {
		installID, _ = readInstallID(cfg.ConfigDir)
	}
	dbPath := DBPath(cfg)
	var st *store.Store
	if ro {
		st, err = store.OpenReadOnly(dbPath)
		if errors.Is(err, os.ErrNotExist) {
			st = nil
		} else if err != nil {
			return nil, fmt.Errorf("open state database: %w", err)
		}
	} else {
		st, err = store.Open(dbPath)
		if err != nil {
			return nil, fmt.Errorf("open state database: %w", err)
		}
	}
	return &App{Cfg: cfg, Store: st, Vocab: vocab, VocabRaw: raw, Rules: rules, InstallID: installID, SourceRegistry: source.DefaultRegistry(), Loc: loc, dbPath: dbPath, ownsStore: !ro && st != nil}, nil
}

// OpenWithStore initializes an App using an already opened state store and an
// explicit DB path. The App does not own the store and Close will leave it
// open for the caller. This is used by the center server so processing shares
// one durable state database with ingestion.
func OpenWithStore(cfg *config.Config, dbPath string, st *store.Store) (*App, error) {
	if cfg == nil {
		return nil, errors.New("config is nil")
	}
	if st == nil {
		return nil, errors.New("store is nil")
	}
	if strings.TrimSpace(dbPath) == "" {
		dbPath = DBPath(cfg)
	}
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone: %w", err)
	}
	vocab, raw, _, err := knowledge.Load(cfg.VocabPath)
	if err != nil {
		return nil, fmt.Errorf("load vocabulary %s: %w", cfg.VocabPath, err)
	}
	rules, err := redact.LoadEngine(cfg.RedactRulesPath)
	if err != nil {
		return nil, fmt.Errorf("load redaction rules: %w", err)
	}
	installID, err := ensureInstallID(cfg.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("initialize install id: %w", err)
	}
	return &App{Cfg: cfg, Store: st, Vocab: vocab, VocabRaw: raw, Rules: rules, InstallID: installID, SourceRegistry: source.DefaultRegistry(), Loc: loc, dbPath: dbPath}, nil
}

func (a *App) stateDBPath() string {
	if a != nil && a.dbPath != "" {
		return a.dbPath
	}
	if a != nil && a.Cfg != nil {
		return DBPath(a.Cfg)
	}
	return ""
}

func (a *App) rulesEngine() *redact.Engine {
	if a != nil && a.Rules != nil {
		return a.Rules
	}
	return redact.DefaultEngine()
}

func (a *App) sourceRegistry() *source.Registry {
	if a != nil && a.SourceRegistry != nil {
		return a.SourceRegistry
	}
	return source.DefaultRegistry()
}

func (a *App) installID() string {
	if a != nil && strings.TrimSpace(a.InstallID) != "" {
		return strings.TrimSpace(a.InstallID)
	}
	if a != nil && a.Cfg != nil && a.Cfg.ConfigDir != "" {
		if id, err := ensureInstallID(a.Cfg.ConfigDir); err == nil {
			return id
		}
	}
	return "local-install"
}

func (a *App) Close() error {
	if a.Store != nil && a.ownsStore {
		return a.Store.Close()
	}
	return nil
}

type PreparedMessage struct {
	ID           string
	Role         string
	Time         time.Time
	RedactedText string
	Digest       string
	Anchor       string
}

type PreparedSession struct {
	Ref             model.SessionRef
	Messages        []PreparedMessage
	SourceHash      string
	RedactionCounts map[string]int
	Title           string
}

func digestText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func hashField(h interface{ Write([]byte) (int, error) }, s string) {
	fmt.Fprintf(h, "%d:%s\x00", len(s), s)
}

func uniqueAnchor(id string, used map[string]bool) string {
	base := render.MessageAnchor(id)
	if !used[base] {
		return base
	}
	sum := sha256.Sum256([]byte(id))
	full := hex.EncodeToString(sum[:])
	for n := 8; n <= len(full); n += 8 {
		candidate := base + "-" + full[:n]
		if !used[candidate] {
			return candidate
		}
	}
	for i := 2; ; i++ {
		candidate := fmt.Sprintf("%s-%s-%d", base, full, i)
		if !used[candidate] {
			return candidate
		}
	}
}

func preparedStart(ps *PreparedSession) time.Time {
	if !ps.Ref.CreatedAt.IsZero() {
		return ps.Ref.CreatedAt
	}
	for _, m := range ps.Messages {
		if !m.Time.IsZero() {
			return m.Time
		}
	}
	return time.Unix(0, 0).UTC()
}

// PrepareOptions controls optional work while preparing a session.
type PrepareOptions struct {
	// AllowTitleModel permits an external title-model call for untitled
	// sessions. Previews keep this false so read-only commands never call out.
	AllowTitleModel bool
	// MinUserMessages, when positive, skips title-model calls for sessions
	// below the archive threshold (they would be skipped by the caller anyway).
	MinUserMessages int
	// ExcludeMessages drops an inherited prefix from an explicitly granted Fork.
	// The excluded text is never redacted into output, hashed, titled or stored.
	ExcludeMessages int
	// Retitle forces a fresh model-generated title even when the source or the
	// stored session already has one. It is used by explicit retitle commands.
	Retitle bool
}

// Prepare reads a source session, redacts every message in memory and computes
// a snapshot hash binding preview to approval. Raw text is never persisted.
func (a *App) Prepare(ref model.SessionRef) (*PreparedSession, error) {
	return a.PrepareWithOptions(ref, PrepareOptions{AllowTitleModel: true})
}

// PrepareWithOptions is Prepare with explicit control over external calls.
func (a *App) PrepareWithOptions(ref model.SessionRef, opts PrepareOptions) (*PreparedSession, error) {
	var raw model.RawSession
	var err error
	if adapter, ok := a.sourceRegistry().Adapter(ref.Agent); ok {
		raw, err = adapter.ReadStable(ref)
	} else {
		return nil, fmt.Errorf("unsupported agent %q: no registered source adapter (read-only, skipped)", ref.Agent)
	}
	if err != nil {
		return nil, err
	}
	// Prefer inventory metadata (authoritative path/identity), fill cwd/title from parser.
	if raw.Ref.Cwd != "" && ref.Cwd == "" {
		ref.Cwd = raw.Ref.Cwd
	}
	if ref.CreatedAt.IsZero() {
		ref.CreatedAt = raw.Ref.CreatedAt
	}
	if ref.Title == "" {
		ref.Title = raw.Ref.Title
	}
	if ref.ParentSession == "" {
		ref.ParentSession = raw.Ref.ParentSession
	}
	if ref.Agent == "dsh" {
		// History/override commands reconstruct refs from the state DB, which
		// only stores the absolute source path. Recover the metadata needed by
		// the agent-dump export adapter from the live source and DSH home.
		if ref.DSHRelPath == "" {
			found := false
			for _, home := range a.Cfg.Sources.DshRoots() {
				root := filepath.Join(home, "sessions")
				rel, err := filepath.Rel(root, ref.SourcePath)
				if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
					continue
				}
				ref.DSHRelPath = filepath.ToSlash(rel)
				found = true
				break
			}
			if !found {
				return nil, fmt.Errorf("derive DSH relative log path for %s: outside configured DSH sessions roots", ref.SourcePath)
			}
		}
		if ref.FormatVersion == 0 {
			ref.FormatVersion = raw.Ref.FormatVersion
		}
		if raw.Ref.DSHCompressed || source.IsCompressedPath(ref.SourcePath) {
			ref.DSHCompressed = true
		}
	}
	exclude := opts.ExcludeMessages
	if exclude < 0 {
		exclude = 0
	}
	if exclude > len(raw.Messages) {
		exclude = len(raw.Messages)
	}
	if exclude > 0 {
		// Fork inherited prefix must not leak into a generated title.
		ref.Title = ""
	}
	titleRaw := raw
	if exclude > 0 {
		titleRaw.Messages = raw.Messages[exclude:]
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
	engine := a.rulesEngine()
	counts := map[string]int{}
	title := strings.TrimSpace(ref.Title)
	if title != "" {
		titleRes := engine.Text(title)
		redact.MergeCounts(counts, titleRes.Counts)
		title = strings.TrimSpace(titleRes.Text)
	}
	if opts.Retitle {
		// Explicit retitle discards source/stored titles so the model can name the
		// session from its full conversation.
		title = ""
	}
	// Reuse the title already assigned to an archived session so re-scans and
	// offline previews stay deterministic and never pay for another model call.
	if title == "" && existing != nil && !opts.Retitle {
		if existingTitle := strings.TrimSpace(existing.Title); existingTitle != "" {
			titleRes := engine.Text(existingTitle)
			redact.MergeCounts(counts, titleRes.Counts)
			title = strings.TrimSpace(titleRes.Text)
		}
	}
	if title == "" {
		conversation := conversationForTitleWithEngine(titleRaw.Messages, engine)
		canCallModel := opts.AllowTitleModel && a.Cfg.TitleModel.Enabled() && len(conversation) > 0 &&
			(opts.MinUserMessages <= 0 || countModelUserMessages(titleRaw.Messages) >= opts.MinUserMessages)
		if canCallModel {
			generated, terr := a.generateSessionTitle(conversation)
			if terr != nil {
				return nil, terr
			}
			titleRes := engine.Text(generated)
			redact.MergeCounts(counts, titleRes.Counts)
			title = strings.TrimSpace(titleRes.Text)
			if title == "" {
				return nil, errors.New("title model returned an empty title")
			}
		}
	}
	if title == "" {
		title = fallbackTitleFromMessagesWithEngine(titleRaw.Messages, engine)
	}
	ref.Title = title

	ps := &PreparedSession{Ref: ref, RedactionCounts: counts, Title: ref.Title}
	// Reserved anchors preserve block IDs across edits and never reuse the
	// anchor of a message that disappeared from the live source.
	reserved := map[string]string{}
	used := map[string]bool{}
	if existing != nil {
		{
			anchors, err := a.Store.ListMessageAnchors(existing.ID)
			if err != nil {
				return nil, err
			}
			stored, err := a.Store.ListMessages(existing.ID)
			if err != nil {
				return nil, err
			}
			for _, m := range stored {
				if m.MessageID != "" && m.Anchor != "" {
					if _, ok := anchors[m.MessageID]; !ok {
						anchors[m.MessageID] = m.Anchor
					}
				}
			}
			extraIDs := make([]string, 0, len(anchors))
			for id := range anchors {
				if _, ok := reserved[id]; !ok {
					extraIDs = append(extraIDs, id)
				}
			}
			sort.Strings(extraIDs)
			for _, m := range stored {
				if m.MessageID == "" || m.Anchor == "" {
					continue
				}
				if _, ok := reserved[m.MessageID]; ok {
					continue
				}
				reserved[m.MessageID] = m.Anchor
				used[m.Anchor] = true
			}
			for _, id := range extraIDs {
				if id == "" || anchors[id] == "" {
					continue
				}
				reserved[id] = anchors[id]
				used[anchors[id]] = true
			}
		}
	}
	reservedOwner := map[string]string{}
	reservedIDs := make([]string, 0, len(reserved))
	for id := range reserved {
		reservedIDs = append(reservedIDs, id)
	}
	sort.Strings(reservedIDs)
	for _, id := range reservedIDs {
		anchor := reserved[id]
		if owner, exists := reservedOwner[anchor]; !exists || id < owner {
			reservedOwner[anchor] = id
		}
	}
	claimed := map[string]string{}
	seenIDs := map[string]int{}
	h := sha256.New()
	hashField(h, "v2")
	hashField(h, ref.Agent)
	hashField(h, ref.SourceID)
	hashField(h, ref.SourcePath)
	created := ""
	if !ref.CreatedAt.IsZero() {
		// The state DB stores started_at at second precision; hash the same
		// precision so live scans and history preview/approval agree.
		created = ref.CreatedAt.UTC().Format(time.RFC3339)
	}
	hashField(h, created)
	hashField(h, ref.Title)
	for i, m := range raw.Messages {
		if i < exclude {
			continue
		}
		id := strings.TrimSpace(m.ID)
		if id == "" {
			id = fmt.Sprintf("msg-%d", i+1)
		}
		seenIDs[id]++
		if seenIDs[id] > 1 {
			id = fmt.Sprintf("%s-%d", id, seenIDs[id])
		}
		rr := engine.Text(m.Text)
		redact.MergeCounts(counts, rr.Counts)
		anchor := ""
		if reservedAnchor, ok := reserved[id]; ok && reservedOwner[reservedAnchor] == id && claimed[reservedAnchor] == "" {
			anchor = reservedAnchor
		}
		if anchor == "" {
			anchor = uniqueAnchor(id, used)
		}
		claimed[anchor] = id
		used[anchor] = true
		pm := PreparedMessage{
			ID:           id,
			Role:         m.Role,
			Time:         m.Time,
			RedactedText: rr.Text,
			Digest:       render.RenderedTextDigest(rr.Text),
			Anchor:       anchor,
		}
		ps.Messages = append(ps.Messages, pm)
		hashField(h, pm.ID)
		hashField(h, pm.Role)
		mt := ""
		if !pm.Time.IsZero() {
			mt = pm.Time.UTC().Format(time.RFC3339Nano)
		}
		hashField(h, mt)
		hashField(h, pm.RedactedText)
	}
	if ref.Agent == "pi" || ref.Agent == "dsh" {
		if err := a.validateWithAgentDump(ref, raw); err != nil {
			return nil, err
		}
	}
	ps.SourceHash = hex.EncodeToString(h.Sum(nil))
	return ps, nil
}

// validateWithAgentDump cross-checks the Go parser result against the fixed
// local agent-dump binary whenever it is available and executable. The export
// runs in an isolated temporary workspace provided by the agentdump package and
// is discarded immediately; only message IDs/roles are compared.
func (a *App) validateWithAgentDump(ref model.SessionRef, raw model.RawSession) error {
	binary := strings.TrimSpace(a.Cfg.Sources.AgentDump)
	if binary == "" {
		return nil
	}
	info, err := os.Stat(binary)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return nil
	}
	client := agentdump.New(binary, a.Cfg.Sources.AgentDumpTimeoutSeconds)
	ex, err := client.Export(context.Background(), ref)
	if err != nil {
		return fmt.Errorf("agent-dump validation failed: %w", err)
	}
	want := agentdump.SignatureOfRaw(raw.Messages)
	got := agentdump.FilterSignature(agentdump.SignatureOfExport(ex), raw.IgnoredExportIDs)
	if !agentdump.SameSignature(want, got) {
		return fmt.Errorf("agent-dump validation mismatch for %s/%s: Go parser saw %d messages, agent-dump saw %d after filtering", ref.Agent, ref.SourceID, len(want), len(got))
	}
	return nil
}

func sourceKey(agent, sourceID string) string {
	return agent + "\x00" + sourceID
}

type duplicateGroup struct {
	Key    string
	Winner model.SessionRef
	Losers []model.SessionRef
}

// uniqueMainRefs groups main sessions by (agent, source_id). When multiple
// copies exist for one source id (for example live backups), the copy with the
// latest UpdatedAt wins; FormatVersion then input order break ties. Returning
// the winner here lets callers process it while separately blacklisting losers.
func uniqueMainRefs(refs []model.SessionRef) (unique []model.SessionRef, duplicates []duplicateGroup) {
	groups := map[string][]model.SessionRef{}
	order := []string{}
	for _, ref := range refs {
		if ref.SourceKind != model.KindMain {
			continue
		}
		k := sourceKey(ref.Agent, ref.SourceID)
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], ref)
	}
	for _, k := range order {
		g := groups[k]
		sort.SliceStable(g, func(i, j int) bool {
			if !g[i].UpdatedAt.Equal(g[j].UpdatedAt) {
				return g[i].UpdatedAt.After(g[j].UpdatedAt)
			}
			if g[i].FormatVersion != g[j].FormatVersion {
				return g[i].FormatVersion > g[j].FormatVersion
			}
			return false
		})
		unique = append(unique, g[0])
		if len(g) > 1 {
			duplicates = append(duplicates, duplicateGroup{
				Key:    k,
				Winner: g[0],
				Losers: append([]model.SessionRef(nil), g[1:]...),
			})
		}
	}
	return unique, duplicates
}

// sourceBlacklistPath maps a session ref to the path tracked in source_blacklist.
// DSH blacklists the session directory; Pi blacklists the session file.
func sourceBlacklistPath(ref model.SessionRef) string {
	p := filepath.Clean(ref.SourcePath)
	if ref.Agent == "dsh" {
		return filepath.Dir(p)
	}
	return p
}

func (a *App) projectByName(name string) (*config.Project, bool) {
	for i := range a.Cfg.Projects {
		if a.Cfg.Projects[i].Name == name {
			p := a.Cfg.Projects[i]
			return &p, true
		}
	}
	return nil, false
}

func (a *App) projectForCwd(cwd string) (*config.Project, bool) {
	if strings.TrimSpace(cwd) == "" {
		return nil, false
	}
	return a.Cfg.FindProject(cwd)
}

func storeRoleMessages(ps *PreparedSession) []store.Message {
	out := make([]store.Message, 0, len(ps.Messages))
	for i, m := range ps.Messages {
		anchor := m.Anchor
		if anchor == "" {
			anchor = render.MessageAnchor(m.ID)
		}
		out = append(out, store.Message{
			MessageID:    m.ID,
			Seq:          i + 1,
			Role:         m.Role,
			Time:         formatMessageTime(m.Time),
			RedactedText: m.RedactedText,
			Digest:       m.Digest,
			Anchor:       anchor,
		})
	}
	return out
}

func formatMessageTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func parseStoredTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func (a *App) effectiveMessagesFromPrepared(sessionID int64, ps *PreparedSession) ([]model.Message, []store.Override, []store.ConceptDecision, error) {
	var overrides []store.Override
	var decisions []store.ConceptDecision
	if a.Store != nil {
		var err error
		overrides, err = a.Store.ListMessageOverrides(sessionID)
		if err != nil {
			return nil, nil, nil, err
		}
		decisions, err = a.Store.ListConceptDecisions(sessionID)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	excluded := map[string]bool{}
	for _, o := range overrides {
		if o.Action == "exclude" {
			excluded[o.MessageID] = true
		}
	}
	var msgs []model.Message
	for _, m := range ps.Messages {
		// User messages are always preserved.
		if m.Role != "user" && excluded[m.ID] {
			continue
		}
		msgs = append(msgs, model.Message{ID: m.ID, Role: m.Role, Text: m.RedactedText, Time: m.Time, Anchor: m.Anchor})
	}
	return msgs, overrides, decisions, nil
}

func (a *App) effectiveMessagesFromStore(sessionID int64) ([]model.Message, []store.Override, []store.ConceptDecision, error) {
	stored, err := a.Store.ListMessages(sessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	overrides, err := a.Store.ListMessageOverrides(sessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	decisions, err := a.Store.ListConceptDecisions(sessionID)
	if err != nil {
		return nil, nil, nil, err
	}
	excluded := map[string]bool{}
	for _, o := range overrides {
		if o.Action == "exclude" {
			excluded[o.MessageID] = true
		}
	}
	var msgs []model.Message
	for _, m := range stored {
		if m.Role != "user" && excluded[m.MessageID] {
			continue
		}
		msgs = append(msgs, model.Message{ID: m.MessageID, Role: m.Role, Text: m.RedactedText, Time: parseStoredTime(m.Time), Anchor: m.Anchor})
	}
	return msgs, overrides, decisions, nil
}

func (a *App) matchesFor(sessionID int64, msgs []model.Message, decisions []store.ConceptDecision) []knowledge.Match {
	auto := knowledge.Detect(msgs, a.Vocab)
	byID := map[string]store.ConceptDecision{}
	for _, d := range decisions {
		byID[d.ConceptID] = d
	}
	var out []knowledge.Match
	seen := map[string]bool{}
	for _, m := range auto {
		if d, ok := byID[m.Concept.ID]; ok && d.Action == "exclude" {
			continue
		}
		out = append(out, m)
		seen[m.Concept.ID] = true
	}
	// Include manually added concepts not automatically matched.
	for _, c := range a.Vocab.Concepts {
		if seen[c.ID] {
			continue
		}
		if d, ok := byID[c.ID]; ok && d.Action == "include" {
			out = append(out, knowledge.Match{Concept: c})
			seen[c.ID] = true
		}
	}
	return out
}

func (a *App) safeVaultPath(rel string) (string, error) {
	rel = filepath.ToSlash(strings.TrimSpace(rel))
	if rel == "" {
		return "", errors.New("empty vault path")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("vault path escapes repository: %s", rel)
	}
	root := filepath.Clean(a.Cfg.VaultRepo)
	full := filepath.Join(root, clean)
	relCheck, err := filepath.Rel(root, full)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("vault path escapes repository: %s", rel)
	}
	// Ensure no existing path component is a symlink.
	parts := strings.Split(relCheck, string(filepath.Separator))
	cur := root
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, lerr := os.Lstat(cur)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				continue
			}
			return "", lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("vault path contains symlink: %s", rel)
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", fmt.Errorf("vault path parent is not a directory: %s", rel)
		}
	}
	return full, nil
}

// writeManaged atomically writes a tool-owned Markdown note, detecting manual
// edits and untracked existing files. It refuses to overwrite user changes.
func (a *App) writeManaged(relPath, kind string, sessionID int64, content []byte) (bool, error) {
	full, err := a.safeVaultPath(relPath)
	if err != nil {
		return false, err
	}
	relSlash := filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPath)))
	newHash := store.FileSHA256(content)
	current, readErr := os.ReadFile(full)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, readErr
	}
	managedHash, _, managed, err := a.Store.GetManagedFile(relSlash)
	if err != nil {
		return false, err
	}
	if exists {
		info, err := os.Lstat(full)
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, &ConflictError{Path: relPath, Reason: "existing path is not a regular file"}
		}
		curHash := store.FileSHA256(current)
		if curHash == newHash {
			if managed && curHash == managedHash {
				return false, nil
			}
			// Crash recovery / adoption: content is already exactly what s2o
			// wants to write, so register it without touching the file.
			if err := a.Store.SetManagedFile(relSlash, kind, sessionID, newHash); err != nil {
				return false, err
			}
			return false, nil
		}
		if !managed {
			return false, &ConflictError{Path: relPath, Reason: "existing file is not tracked by s2o"}
		}
		if curHash != managedHash {
			return false, &ConflictError{Path: relPath, Reason: "manual edits detected (file differs from last managed version)"}
		}
	} else if managed {
		return false, &ConflictError{Path: relPath, Reason: "managed note is missing from the vault"}
	}
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".s2o-*.tmp")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return false, err
	}
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmpName, full); err != nil {
		return false, err
	}
	if err := a.Store.SetManagedFile(relSlash, kind, sessionID, newHash); err != nil {
		return false, err
	}
	return true, nil
}

type renderOutcome struct {
	Content     string
	ContentHash string
	Matches     []knowledge.Match
	Messages    []model.Message
	Changed     bool
	RelPath     string
}

func (a *App) renderSessionContent(sess *store.Session, ps *PreparedSession) (*renderOutcome, error) {
	project, ok := a.projectByName(sess.Project)
	if !ok {
		return nil, fmt.Errorf("project %q is not configured", sess.Project)
	}
	a.initSessionOwnership(sess, &ps.Ref)
	if _, _, err := a.checkOwnershipForWrite(sess, sess.RawPath); err != nil {
		return nil, err
	}
	msgs, overrides, decisions, err := a.effectiveMessagesFromPrepared(sess.ID, ps)
	if err != nil {
		return nil, err
	}
	matches := a.matchesFor(sess.ID, msgs, decisions)
	matches = a.applyApprovedSuggestions(sess, msgs, matches, decisions)
	var frontTags []string
	if a.Store != nil {
		tags, terr := a.Store.ListSessionTechTags(sess.ID)
		if terr != nil {
			return nil, terr
		}
		if len(tags) > 0 || (a.Cfg != nil && a.Cfg.Taxonomy.Enabled) {
			frontTags = make([]string, 0, len(tags))
			for _, tag := range tags {
				frontTags = append(frontTags, tag.Tag)
			}
		}
	}
	block, err := a.buildManagementBlock(sess, ps, msgs, matches, overrides, decisions)
	if err != nil {
		return nil, err
	}
	ref := ps.Ref
	ref.ParentSession = sess.ParentSession
	content, err := render.RenderRawNote(render.RawNoteInput{
		Ref:             ref,
		Project:         *project,
		Messages:        msgs,
		Matches:         matches,
		Tags:            frontTags,
		RedactionCounts: ps.RedactionCounts,
		Location:        a.Loc,
		RawSessionsDir:  a.Cfg.RawSessionsDir,
		DeviceName:      a.Cfg.DeviceName,
		ParentSession:   sess.ParentSession,
		Management:      block,
		RawNotePath:     sess.RawPath,
	})
	if err != nil {
		return nil, err
	}
	contentHash := store.FileSHA256([]byte(content))
	return &renderOutcome{
		Content:     content,
		ContentHash: contentHash,
		Matches:     matches,
		Messages:    msgs,
		RelPath:     sess.RawPath,
	}, nil
}

func (a *App) renderAndWriteSession(sess *store.Session, ps *PreparedSession) (*renderOutcome, error) {
	outcome, err := a.renderSessionContent(sess, ps)
	if err != nil {
		return nil, err
	}
	changed, werr := a.writeManaged(sess.RawPath, "raw", sess.ID, []byte(outcome.Content))
	if werr != nil {
		return nil, werr
	}
	outcome.Changed = changed
	return outcome, nil
}

// RebuildProjectNote regenerates a project index note from stored managed sessions.
func (a *App) RebuildProjectNote(projectName string) (string, bool, error) {
	project, ok := a.projectByName(projectName)
	if !ok {
		return "", false, fmt.Errorf("unknown project %q", projectName)
	}
	sessions, err := a.Store.ListSessions()
	if err != nil {
		return "", false, err
	}
	type item struct {
		sess    store.Session
		started time.Time
	}
	var items []item
	for _, s := range sessions {
		if s.Project != projectName || s.RawPath == "" {
			continue
		}
		if s.Status != store.StatusArchived && s.Status != store.StatusApprovedHistory {
			continue
		}
		items = append(items, item{sess: s, started: parseStoredTime(s.StartedAt)})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].started.Equal(items[j].started) {
			if items[i].sess.Agent == items[j].sess.Agent {
				return items[i].sess.SourceID < items[j].sess.SourceID
			}
			return items[i].sess.Agent < items[j].sess.Agent
		}
		return items[i].started.Before(items[j].started)
	})
	var projectSessions []render.ProjectSession
	concepts := map[string]knowledge.Concept{}
	for _, it := range items {
		msgs, _, decisions, err := a.effectiveMessagesFromStore(it.sess.ID)
		if err != nil {
			return "", false, err
		}
		for _, m := range a.matchesFor(it.sess.ID, msgs, decisions) {
			concepts[m.Concept.ID] = m.Concept
		}
		date := it.started.In(a.Loc).Format("2006-01-02")
		title := it.sess.Title
		if title == "" {
			title = it.sess.SourceID
		}
		projectSessions = append(projectSessions, render.ProjectSession{
			RelPath: it.sess.RawPath,
			Title:   title,
			Date:    date,
			Agent:   it.sess.Agent,
		})
	}
	conceptList := make([]knowledge.Concept, 0, len(concepts))
	for _, c := range concepts {
		conceptList = append(conceptList, c)
	}
	sort.Slice(conceptList, func(i, j int) bool {
		if conceptList[i].Name == conceptList[j].Name {
			return conceptList[i].ID < conceptList[j].ID
		}
		return conceptList[i].Name < conceptList[j].Name
	})
	content, err := render.RenderProjectNote(render.ProjectNoteInput{
		Project:  *project,
		Sessions: projectSessions,
		Concepts: conceptList,
	})
	if err != nil {
		return "", false, err
	}
	rel := render.ProjectNoteRelPath(*project)
	changed, err := a.writeManaged(rel, "project", 0, []byte(content))
	if err != nil {
		// A fresh installation may process into a vault that already has
		// legacy project notes not tracked by this state DB. Preserve them
		// rather than treating the untracked file as a fatal conflict.
		var ce *ConflictError
		if errors.As(err, &ce) && ce.Reason == "existing file is not tracked by s2o" {
			return rel, false, nil
		}
		return rel, false, err
	}
	return rel, changed, nil
}

// ValidateManagedFiles verifies managed files still match last written hashes.
func (a *App) ValidateManagedFiles() ([]string, error) {
	managed, err := a.Store.ListManagedFiles()
	if err != nil {
		return nil, err
	}
	var conflicts []string
	for rel, hash := range managed {
		full, err := a.safeVaultPath(rel)
		if err != nil {
			conflicts = append(conflicts, rel+": "+err.Error())
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			conflicts = append(conflicts, rel+": missing or unreadable")
			continue
		}
		if store.FileSHA256(b) != hash {
			conflicts = append(conflicts, rel+": manual edits detected")
		}
	}
	sort.Strings(conflicts)
	return conflicts, nil
}
