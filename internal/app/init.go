package app

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/hostinfo"
	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/redact"
	"github.com/flyhigao/session2obesidian/internal/source"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type InitOptions struct {
	ConfigPath     string
	DeviceName     string
	Timezone       string
	VaultRepo      string
	RawSessionsDir string
	PiRoot         string
	DshHome        string
	DshHomes       []string
	AgentDump      string
	Projects       []config.Project
	TechStack      []string
	Git            config.GitConfig
	Force          bool
}

type InitResult struct {
	ConfigPath         string         `json:"config_path"`
	DBPath             string         `json:"db_path"`
	VocabPath          string         `json:"vocab_path"`
	VaultRepo          string         `json:"vault_repo"`
	BaselineAt         string         `json:"baseline_at"`
	BaselineMain       int            `json:"baseline_main_sessions"`
	PendingHistory     int            `json:"pending_history"`
	DuplicatesResolved int            `json:"duplicates_resolved"`
	Blacklisted        int            `json:"blacklisted"`
	SkippedEmpty       int            `json:"skipped_empty"`
	SkippedFewUserMsgs int            `json:"skipped_few_user_messages"`
	Kinds              map[string]int `json:"kinds"`
	Issues             []model.Issue  `json:"issues,omitempty"`
}

func randomDeviceID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "dev-" + hex.EncodeToString(b[:]), nil
}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func defaultAgentDumpPath() string {
	if p, err := exec.LookPath("agent-dump"); err == nil {
		abs, _ := filepath.Abs(p)
		return abs
	}
	candidates := []string{
		filepath.Join(homeDir(), ".local", "bin", "agent-dump"),
		filepath.Join(homeDir(), ".cache", "s2o-dev", "agent-dump"),
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			abs, _ := filepath.Abs(p)
			return abs
		}
	}
	return candidates[0]
}

// Init validates and saves configuration, generates vocabulary if absent,
// creates the state database and records the existing main sessions as
// pending history. It never writes raw notes or touches Git remotes.
func Init(opts InitOptions) (*InitResult, error) {
	configPath := opts.ConfigPath
	if strings.TrimSpace(configPath) == "" {
		var err error
		configPath, err = config.DefaultConfigPath()
		if err != nil {
			return nil, err
		}
	} else {
		abs, err := filepath.Abs(configPath)
		if err != nil {
			return nil, err
		}
		configPath = abs
	}
	if _, err := os.Stat(configPath); err == nil && !opts.Force {
		return nil, fmt.Errorf("config already exists at %s (use --force to replace it)", configPath)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	configDir := filepath.Dir(configPath)
	if strings.TrimSpace(opts.VaultRepo) == "" {
		return nil, errors.New("init: --vault is required")
	}
	vault, err := filepath.Abs(opts.VaultRepo)
	if err != nil {
		return nil, err
	}
	deviceID, err := randomDeviceID()
	if err != nil {
		return nil, err
	}
	timezone := strings.TrimSpace(opts.Timezone)
	if timezone == "" {
		timezone = config.DetectTimezone()
	}
	rawDir := strings.TrimSpace(opts.RawSessionsDir)
	if rawDir == "" {
		rawDir = "raw-sessions"
	}
	piRoot := strings.TrimSpace(opts.PiRoot)
	if piRoot == "" {
		if p := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_SESSION_DIR")); p != "" {
			piRoot = p
		} else {
			piRoot = filepath.Join(homeDir(), ".pi", "agent", "sessions")
		}
	}
	piRoot, err = filepath.Abs(piRoot)
	if err != nil {
		return nil, err
	}
	dshHome := strings.TrimSpace(opts.DshHome)
	if dshHome == "" {
		if p := strings.TrimSpace(os.Getenv("DSH_HOME")); p != "" {
			dshHome = p
		} else {
			dshHome = filepath.Join(homeDir(), ".dsh")
		}
	}
	dshHome, err = filepath.Abs(dshHome)
	if err != nil {
		return nil, err
	}
	var dshHomes []string
	for _, raw := range opts.DshHomes {
		h := strings.TrimSpace(raw)
		if h == "" {
			continue
		}
		abs, err := filepath.Abs(h)
		if err != nil {
			return nil, err
		}
		dshHomes = append(dshHomes, filepath.Clean(abs))
	}
	agentDump := strings.TrimSpace(opts.AgentDump)
	if agentDump == "" {
		agentDump = defaultAgentDumpPath()
	}
	agentDump, err = filepath.Abs(agentDump)
	if err != nil {
		return nil, err
	}
	vocabPath := config.DefaultVocabPathIn(configDir)
	deviceName := strings.TrimSpace(opts.DeviceName)
	if deviceName == "" {
		deviceName = hostinfo.CurrentDisplayName()
		if deviceName == "" {
			deviceName = "device"
		}
	}
	cfg := &config.Config{
		Schema:         config.Schema,
		DeviceID:       deviceID,
		DeviceName:     deviceName,
		Timezone:       timezone,
		VaultRepo:      filepath.Clean(vault),
		RawSessionsDir: rawDir,
		VocabPath:      vocabPath,
		Sources: config.SourceConfig{
			PiRoot:                  filepath.Clean(piRoot),
			DshHome:                 filepath.Clean(dshHome),
			DshHomes:                dshHomes,
			AgentDump:               filepath.Clean(agentDump),
			AgentDumpTimeoutSeconds: 30,
		},
		Projects:  append([]config.Project(nil), opts.Projects...),
		Git:       opts.Git,
		ConfigDir: configDir,
		Path:      configPath,
	}
	if cfg.Git.Branch == "" {
		cfg.Git.Branch = "main"
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	// Load existing vocabulary or generate the default before writing config.
	var vocabBytes []byte
	if _, raw, _, err := knowledge.Load(vocabPath); err == nil {
		vocabBytes = raw
	} else if errors.Is(err, os.ErrNotExist) {
		v := knowledge.DefaultVocab(opts.TechStack)
		if err := v.Validate(); err != nil {
			return nil, fmt.Errorf("default vocabulary invalid: %w", err)
		}
		// Write using temporary file via WriteYAML after ensuring directory.
		if err := os.MkdirAll(configDir, 0o700); err != nil {
			return nil, err
		}
		if err := v.WriteYAML(vocabPath); err != nil {
			return nil, err
		}
		vocabBytes, err = os.ReadFile(vocabPath)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	_ = vocabBytes
	if err := os.MkdirAll(cfg.VaultRepo, 0o755); err != nil {
		return nil, fmt.Errorf("create vault repo: %w", err)
	}
	rawFull, err := filepath.Abs(filepath.Join(cfg.VaultRepo, filepath.FromSlash(cfg.RawSessionsDir)))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(rawFull, 0o755); err != nil {
		return nil, fmt.Errorf("create raw sessions dir: %w", err)
	}
	if err := cfg.Save(); err != nil {
		return nil, err
	}

	dbPath := DBPath(cfg)
	st, err := store.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open state database: %w", err)
	}
	defer st.Close()

	baseline := time.Now().UTC()
	baselineStr := baseline.Format(time.RFC3339Nano)
	if err := st.SetMeta("baseline_at", baselineStr); err != nil {
		return nil, err
	}
	_ = st.SetMeta("config_path", configPath)

	excluded, err := st.ListBlacklistedPaths()
	if err != nil {
		return nil, err
	}
	engine, err := redact.LoadEngine(cfg.RedactRulesPath)
	if err != nil {
		return nil, fmt.Errorf("load redaction rules: %w", err)
	}
	installID, err := ensureInstallID(cfg.ConfigDir)
	if err != nil {
		return nil, fmt.Errorf("initialize install id: %w", err)
	}
	inv := source.DefaultRegistry().DiscoverInventory(scanOptionsForConfig(cfg, excluded))
	kindCounts := map[string]int{}
	for k, v := range model.CountKinds(inv.All()) {
		kindCounts[string(k)] = v
	}
	res := &InitResult{
		ConfigPath:  configPath,
		DBPath:      dbPath,
		VocabPath:   vocabPath,
		VaultRepo:   cfg.VaultRepo,
		BaselineAt:  baselineStr,
		Blacklisted: inv.SkippedBlacklisted,
		Kinds:       kindCounts,
		Issues:      append([]model.Issue(nil), inv.Issues...),
	}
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
	res.DuplicatesResolved = len(duplicates)
	for _, ref := range uniqueMain {
		var raw model.RawSession
		var perr error
		if adapter, ok := source.DefaultRegistry().Adapter(ref.Agent); ok {
			raw, perr = adapter.ReadStable(ref)
		} else {
			perr = fmt.Errorf("unsupported source adapter %q (not verified; skipped read-only)", ref.Agent)
		}
		if perr != nil {
			res.Issues = append(res.Issues, model.Issue{Agent: ref.Agent, Path: ref.SourcePath, Error: "parse failed during baseline: " + perr.Error()})
			continue
		}
		if len(raw.Messages) == 0 {
			res.SkippedEmpty++
			continue
		}
		res.BaselineMain++
		if countModelUserMessages(raw.Messages) < MinimumUserMessages {
			res.SkippedFewUserMsgs++
			continue
		}
		if raw.Ref.Title != "" {
			ref.Title = raw.Ref.Title
		}
		if dup, ok := dupByKey[sourceKey(ref.Agent, ref.SourceID)]; ok {
			for _, loser := range dup.Losers {
				reason := fmt.Sprintf("older duplicate of %s/%s; kept %s", ref.Agent, ref.SourceID, ref.SourcePath)
				if err := st.BlacklistSource(sourceBlacklistPath(loser), loser.Agent, loser.SourceID, reason); err != nil {
					res.Issues = append(res.Issues, model.Issue{Agent: loser.Agent, Path: loser.SourcePath, Error: "blacklist duplicate failed: " + err.Error()})
					continue
				}
				res.Blacklisted++
			}
		}
		projectName := ""
		if p, ok := cfg.FindProject(ref.Cwd); ok {
			projectName = p.Name
		}
		if projectName == "" {
			res.Issues = append(res.Issues, model.Issue{
				Agent: ref.Agent,
				Path:  ref.SourcePath,
				Error: fmt.Sprintf("unclassified project for session %q (cwd %s); skipped during baseline", ref.SourceID, ref.Cwd),
			})
			continue
		}
		title := strings.TrimSpace(engine.Text(ref.Title).Text)
		if existing, err := st.GetSessionBySource(ref.Agent, ref.SourceID); err == nil && existing != nil {
			continue
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		sess := store.Session{
			Agent:          ref.Agent,
			SourceID:       ref.SourceID,
			SourcePath:     ref.SourcePath,
			SourceKind:     string(ref.SourceKind),
			Project:        projectName,
			Title:          title,
			StartedAt:      formatSessionTime(ref.CreatedAt),
			Status:         store.StatusPendingHistory,
			BaselineAt:     baselineStr,
			OriginDeviceID: cfg.DeviceID,
			OwnerDeviceID:  cfg.DeviceID,
			OwnerInstallID: installID,
			OwnerEpoch:     1,
			Timezone:       cfg.Timezone,
			ParentSession:  ref.ParentSession,
			RulesVersion:   engine.Version(),
			RulesHash:      engine.Hash(),
		}
		if _, err := st.InsertSession(sess); err != nil {
			return nil, fmt.Errorf("insert baseline session %s/%s: %w", ref.Agent, ref.SourceID, err)
		}
		res.PendingHistory++
	}
	return res, nil
}

func formatSessionTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
