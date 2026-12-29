// Package center implements the center-server processing pipeline: rebuilding a
// device's raw session view from the content-addressed archive, feeding it
// through the existing app scan/redact/render/knowledge pipeline, and solo
// publishing managed note paths through the existing GitSync publisher.
package center

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/hostinfo"
	"github.com/flyhigao/session2obesidian/internal/ingest"
	"github.com/flyhigao/session2obesidian/internal/knowledge"
)

// BuildAppConfig translates the center-server configuration into the existing
// single-machine app configuration using the configured fallback device name.
// extraSources are the materialized raw roots created from that device's
// archived files.
func BuildAppConfig(ing *ingest.Config, deviceID string, extraSources []config.ExtraSource) (*config.Config, error) {
	deviceName := ""
	if ing != nil {
		deviceName = strings.TrimSpace(ing.DeviceName)
	}
	if deviceName == "" {
		deviceName = hostinfo.CurrentDisplayName()
	}
	if deviceName == "" && ing != nil {
		deviceName = ing.DeviceID
	}
	return BuildAppConfigForDevice(ing, deviceID, deviceName, extraSources)
}

// BuildAppConfigForDevice builds the app configuration for one device using
// that device's display name (typically <hostname>[-<static-ip>]).
func BuildAppConfigForDevice(ing *ingest.Config, deviceID, deviceName string, extraSources []config.ExtraSource) (*config.Config, error) {
	if ing == nil {
		return nil, errors.New("ingest config is nil")
	}
	if strings.TrimSpace(ing.ConfigPath) == "" {
		return nil, errors.New("config path is required")
	}
	configDir := filepath.Dir(ing.ConfigPath)
	if strings.TrimSpace(ing.VaultRepo) == "" {
		return nil, errors.New("vault_repo is required for processing")
	}
	if len(ing.Projects) == 0 {
		return nil, errors.New("at least one project is required for processing")
	}
	deviceName = strings.TrimSpace(deviceName)
	if deviceName == "" {
		return nil, errors.New("device_name is required")
	}

	vocabPath := strings.TrimSpace(ing.VocabPath)
	if vocabPath == "" {
		vocabPath = config.DefaultVocabPathIn(configDir)
	}
	if _, err := os.Stat(vocabPath); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(vocabPath), 0o700); err != nil {
			return nil, fmt.Errorf("create vocabulary directory: %w", err)
		}
		if err := knowledge.DefaultVocab(nil).WriteYAML(vocabPath); err != nil {
			return nil, fmt.Errorf("write starter vocabulary %s: %w", vocabPath, err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("stat vocabulary %s: %w", vocabPath, err)
	}

	info, err := os.Stat(ing.VaultRepo)
	if err != nil {
		return nil, fmt.Errorf("vault_repo: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("vault_repo %q is not a directory", ing.VaultRepo)
	}

	placeholderBase := filepath.Join(ing.WorkDir, "_placeholders")
	piRoot := strings.TrimSpace(ing.SourcesRoots.PiRoot)
	if piRoot == "" {
		piRoot = filepath.Join(placeholderBase, "pi")
	}
	dshHome := strings.TrimSpace(ing.SourcesRoots.DshHome)
	if dshHome == "" {
		dshHome = filepath.Join(placeholderBase, "dsh")
	}
	agentDump := strings.TrimSpace(ing.SourcesRoots.AgentDump)
	if agentDump == "" {
		agentDump = filepath.Join(placeholderBase, "agent-dump")
	}
	for _, d := range []string{piRoot, dshHome, agentDump, ing.WorkDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, fmt.Errorf("create directory %s: %w", d, err)
		}
	}

	rawSessionsDir := strings.TrimSpace(ing.RawSessionsDir)
	if rawSessionsDir == "" {
		rawSessionsDir = "raw/sessions"
	}

	projects := make([]config.Project, len(ing.Projects))
	copy(projects, ing.Projects)
	gitCfg := ing.Git
	// The center processor owns publication after scan so every job has one
	// explicit sync boundary; App scan must not publish implicitly.
	gitCfg.AutoPublish = false

	sources := config.SourceConfig{
		PiRoot:                  piRoot,
		DshHome:                 dshHome,
		DshHomes:                append([]string(nil), ing.SourcesRoots.DshHomes...),
		AgentDump:               agentDump,
		AgentDumpTimeoutSeconds: ing.SourcesRoots.AgentDumpTimeoutSeconds,
	}
	for _, x := range extraSources {
		sources.ExtraSources = append(sources.ExtraSources, config.ExtraSource{Agent: x.Agent, Root: x.Root})
	}

	appCfg := &config.Config{
		Schema:          config.Schema,
		DeviceID:        ing.DeviceID,
		DeviceName:      deviceName,
		Timezone:        ing.Timezone,
		VaultRepo:       ing.VaultRepo,
		RawSessionsDir:  rawSessionsDir,
		VocabPath:       vocabPath,
		RedactRulesPath: ing.RedactRulesPath,
		Sources:         sources,
		Projects:        projects,
		Git:             gitCfg,
		TitleModel:      ing.TitleModel,
		Taxonomy:        ing.Taxonomy,
		Enhancement:     ing.Enhancement,
		Schedule:        ing.Schedule,
		Activity:        ing.Activity,
		ConfigDir:       configDir,
		Path:            ing.ConfigPath,
	}
	if err := appCfg.Validate(); err != nil {
		return nil, fmt.Errorf("processing config: %w", err)
	}
	// Offline mode is the default: no enhancement/model calls unless the
	// operator explicitly enabled and configured them.
	if appCfg.Enhancement.Enabled {
		if err := appCfg.Enhancement.Validate(); err != nil {
			return nil, err
		}
	}
	return appCfg, nil
}
