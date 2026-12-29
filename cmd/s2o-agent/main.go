// Command s2o-agent runs the cross-platform device agent. It scans configured
// raw source roots, packs changed files into <=32 MiB bundles and uploads them
// to the center server's WebDAV inbox.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/agent"
	"github.com/flyhigao/session2obesidian/internal/platform"
)

const version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printHelp(os.Stdout)
		return 0
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-v" {
		fmt.Println("s2o-agent", version)
		return 0
	}
	switch args[0] {
	case "config-check":
		return cmdConfigCheck(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "schedule":
		return cmdSchedule(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		printHelp(os.Stderr)
		return 2
	}
}

func printHelp(w io.Writer) {
	fmt.Fprint(w, `s2o-agent - cross-platform Session2Obsidian device agent

Usage:
  s2o-agent config-check [--config <path>] [--json]
  s2o-agent run --config <path> [--dry-run] [--full] [--force] [--now RFC3339] [--json]
  s2o-agent schedule status --config <path> [--json]
  s2o-agent schedule install --config <path> [--apply] [--interval <minutes>] [--json]
  s2o-agent schedule uninstall --config <path> [--apply] [--json]
  s2o-agent version

The agent uploads raw source files + manifest only. Packing, redaction,
rendering and Git publishing belong to the center server.

schedule install/uninstall are dry-run unless --apply is passed. Supported
schedulers: systemd user timer (Linux), launchd (macOS), Task Scheduler
(Windows).
`)
}

func defaultConfigPath() string {
	if p := strings.TrimSpace(os.Getenv("S2O_AGENT_CONFIG")); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "config.yaml"
	}
	return filepath.Join(dir, "s2o-agent", "config.yaml")
}

func emitJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func failf(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "s2o-agent: "+format+"\n", args...)
	return 1
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func parse(fs *flag.FlagSet, args []string) (bool, error) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return false, err
	}
	if fs.NArg() > 0 {
		return false, fmt.Errorf("unexpected positional argument %q", fs.Arg(0))
	}
	return false, nil
}

func cmdConfigCheck(args []string) int {
	fs := newFlagSet("config-check")
	configPath := fs.String("config", defaultConfigPath(), "agent config path")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	token, tokenSource, tokenErr := cfg.ResolveToken()
	out := map[string]any{
		"valid":            tokenErr == nil,
		"config_path":      cfg.ConfigPath,
		"device_id":        cfg.DeviceID,
		"device_name":      cfg.DisplayName(),
		"timezone":         cfg.Timezone,
		"webdav_url":       cfg.WebDAVURL,
		"username":         cfg.Username,
		"state_file":       cfg.StateFile,
		"cache_dir":        cfg.CacheDir,
		"max_bundle_bytes": cfg.MaxBundleBytes,
		"token_source":     tokenSource,
		"token_present":    token != "",
		"sources":          len(cfg.Sources),
	}
	if tokenErr != nil {
		out["token_error"] = tokenErr.Error()
	}
	if *asJSON {
		emitJSON(out)
		if tokenErr != nil {
			return 1
		}
		return 0
	}
	fmt.Printf("config: %s\n", cfg.ConfigPath)
	fmt.Printf("device: %s (%s)\n", cfg.DeviceID, cfg.DisplayName())
	fmt.Printf("timezone: %s\n", cfg.Timezone)
	fmt.Printf("webdav: %s user=%s\n", cfg.WebDAVURL, cfg.Username)
	fmt.Printf("state: %s\n", cfg.StateFile)
	fmt.Printf("cache: %s\n", cfg.CacheDir)
	fmt.Printf("max bundle bytes: %d\n", cfg.MaxBundleBytes)
	fmt.Printf("sources: %d\n", len(cfg.Sources))
	for _, s := range cfg.Sources {
		fmt.Printf("  - %s (%s) %s\n", s.ID, s.Agent, s.Root)
	}
	fmt.Printf("token: %s present=%v\n", tokenSource, token != "")
	if tokenErr != nil {
		return failf("token: %v", tokenErr)
	}
	fmt.Println("config valid")
	return 0
}

func cmdRun(args []string) int {
	fs := newFlagSet("run")
	configPath := fs.String("config", defaultConfigPath(), "agent config path")
	dryRun := fs.Bool("dry-run", false, "scan and report without writing state or uploading")
	full := fs.Bool("full", false, "force a full snapshot")
	force := fs.Bool("force", false, "run even if this slot was already checked")
	nowFlag := fs.String("now", "", "override current time (RFC3339)")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	var now time.Time
	if strings.TrimSpace(*nowFlag) != "" {
		now, err = time.Parse(time.RFC3339, strings.TrimSpace(*nowFlag))
		if err != nil {
			return failf("invalid --now %q: expected RFC3339: %v", *nowFlag, err)
		}
	}
	token := ""
	if !*dryRun {
		token, _, err = cfg.ResolveToken()
		if err != nil {
			return failf("%v", err)
		}
	}
	a := agent.New(cfg, token)
	if *dryRun {
		a.Uploader = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	summary, runErr := a.Run(ctx, agent.RunOptions{
		DryRun: *dryRun,
		Full:   *full,
		Force:  *force,
		Now:    now,
	})
	if *asJSON {
		emitJSON(summary)
	} else {
		printRunSummary(summary)
	}
	if runErr != nil {
		return failf("%v", runErr)
	}
	return 0
}

func printRunSummary(s agent.RunSummary) {
	fmt.Printf("status: %s\n", s.Status)
	if s.DryRun {
		fmt.Println("dry-run: true (nothing written or uploaded)")
	}
	fmt.Printf("slot: %s captured_at=%s mode=%s full_snapshot=%v\n", s.Slot, s.CapturedAt, s.Mode, s.FullSnapshot)
	if s.RunID != "" {
		fmt.Printf("run_id: %s\n", s.RunID)
	}
	fmt.Printf("files: scanned=%d changed=%d uploaded=%d\n", s.ScannedFiles, s.ChangedFiles, s.UploadedFiles)
	fmt.Printf("bundles: uploaded=%d pending=%d\n", len(s.UploadedBundles), s.PendingBundles)
	for _, b := range s.UploadedBundles {
		fmt.Printf("  - %s (%d/%d files=%d size=%d sha256=%s)\n", b.Name, b.Index, b.Count, b.Files, b.SizeBytes, b.SHA256)
	}
	if s.SkippedReason != "" {
		fmt.Printf("skipped: %s\n", s.SkippedReason)
	}
	for _, w := range s.Warnings {
		fmt.Printf("warning: %s\n", w)
	}
}

func cmdSchedule(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printHelp(os.Stdout)
		return 0
	}
	action := args[0]
	if action != "status" && action != "install" && action != "uninstall" {
		return failf("unknown schedule action %q", action)
	}
	fs := newFlagSet("schedule " + action)
	configPath := fs.String("config", defaultConfigPath(), "agent config path")
	apply := fs.Bool("apply", false, "write scheduler files and run backend commands")
	interval := fs.Int("interval", platform.DefaultIntervalMinutes, "scheduled run interval in minutes")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args[1:]); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	if action != "install" && *apply {
		return failf("--apply is only valid for schedule install")
	}
	cfg, err := agent.LoadConfig(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return failf("determine executable path: %v", err)
	}
	spec := platform.ScheduleSpec{
		Executable:      exe,
		ConfigPath:      cfg.ConfigPath,
		TaskArgs:        []string{"run"},
		IntervalMinutes: *interval,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	switch action {
	case "status":
		plan, states, err := platform.InspectSchedule(runtime.GOOS, spec)
		if err != nil {
			return failf("%v", err)
		}
		if *asJSON {
			emitJSON(map[string]any{
				"goos":      plan.GOOS,
				"name":      plan.Name,
				"files":     states,
				"enable":    plan.Enable,
				"disable":   plan.Disable,
				"installed": anyExists(states),
			})
			return 0
		}
		fmt.Printf("schedule: %s (%s) installed=%v\n", plan.Name, plan.GOOS, anyExists(states))
		for _, st := range states {
			fmt.Printf("  %s exists=%v\n", st.Path, st.Exists)
		}
		return 0
	case "uninstall":
		plan, err := platform.BuildSchedulePlan(runtime.GOOS, spec)
		if err != nil {
			return failf("%v", err)
		}
		if !*apply {
			if *asJSON {
				emitJSON(map[string]any{"dry_run": true, "goos": plan.GOOS, "name": plan.Name, "disable": plan.Disable, "files": plan.Files})
			} else {
				fmt.Printf("dry-run: would uninstall %s (%s); pass --apply to execute\n", plan.Name, plan.GOOS)
				printCommands(plan.Disable)
				for _, f := range plan.Files {
					fmt.Printf("  remove %s\n", f.Path)
				}
			}
			return 0
		}
		if _, err := platform.DisableSchedule(ctx, runtime.GOOS, spec, nil); err != nil {
			return failf("%v", err)
		}
		if *asJSON {
			emitJSON(map[string]any{"uninstalled": true, "goos": plan.GOOS, "name": plan.Name})
		} else {
			fmt.Printf("uninstalled %s (%s)\n", plan.Name, plan.GOOS)
		}
		return 0
	case "install":
		plan, err := platform.BuildSchedulePlan(runtime.GOOS, spec)
		if err != nil {
			return failf("%v", err)
		}
		if !*apply {
			if *asJSON {
				emitJSON(map[string]any{"dry_run": true, "goos": plan.GOOS, "name": plan.Name, "enable": plan.Enable, "files": plan.Files})
			} else {
				fmt.Printf("dry-run: would install %s (%s); pass --apply to execute\n", plan.Name, plan.GOOS)
				for _, f := range plan.Files {
					fmt.Printf("  write %s\n%s\n", f.Path, string(f.Content))
				}
				printCommands(plan.Enable)
			}
			return 0
		}
		if _, err := platform.EnableSchedule(ctx, runtime.GOOS, spec, nil); err != nil {
			return failf("%v", err)
		}
		if *asJSON {
			emitJSON(map[string]any{"installed": true, "goos": plan.GOOS, "name": plan.Name, "files": plan.Files})
		} else {
			fmt.Printf("installed %s (%s)\n", plan.Name, plan.GOOS)
			for _, f := range plan.Files {
				fmt.Printf("  %s\n", f.Path)
			}
		}
		return 0
	}
	return 2
}

func anyExists(states []platform.ScheduleFileState) bool {
	for _, s := range states {
		if s.Exists {
			return true
		}
	}
	return false
}

func printCommands(cmds []platform.ScheduleCommand) {
	for _, c := range cmds {
		fmt.Printf("  run %s %s\n", c.Name, strings.Join(c.Args, " "))
	}
}
