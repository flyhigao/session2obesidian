// Command s2o-server is the center-server entrypoint. Phase 3 implements inbox
// ingestion: scanning WebDAV device inboxes, validating bundles, archiving raw
// content and recording durable processing jobs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/flyhigao/session2obesidian/internal/app"
	"github.com/flyhigao/session2obesidian/internal/center"
	"github.com/flyhigao/session2obesidian/internal/ingest"
	"github.com/flyhigao/session2obesidian/internal/store"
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
		fmt.Println("s2o-server", version)
		return 0
	}
	switch args[0] {
	case "config-check":
		return cmdConfigCheck(args[1:])
	case "ingest":
		return cmdIngest(args[1:])
	case "process":
		return cmdProcess(args[1:])
	case "retitle":
		return cmdRetitle(args[1:])
	case "taxonomy":
		return cmdTaxonomy(args[1:])
	case "tags":
		return cmdTags(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "status":
		return cmdStatus(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		printHelp(os.Stderr)
		return 2
	}
}

func printHelp(w io.Writer) {
	fmt.Fprint(w, `s2o-server - Session2Obsidian center server

Usage:
  s2o-server config-check --config <path> [--json]
  s2o-server ingest --config <path> [--once] [--device <device-id>] [--interval 30s] [--json]
  s2o-server process --config <path> [--once] [--batch <id>] [--interval 30s] [--json]
  s2o-server retitle --config <path> --device <device-id> --session <id> [--json]
  s2o-server taxonomy sync --config <path> [--json]
  s2o-server tags rebuild --config <path> (--all | --session <id>) [--json]
  s2o-server run --config <path> [--once] [--interval 30s] [--error-retry-interval 30m] [--device <device-id>] [--json]
  s2o-server status --config <path> [--json]
  s2o-server version

ingest validates device bundles from serve_root/<device>/inbox, archives raw
content by SHA256 and queues central processing jobs. process materializes
archived raw views through the existing scan/redact/render/knowledge pipeline
and publishes managed note paths via GitSync. run performs ingest then process
in one loop.
`)
}

func defaultConfigPath() string {
	if p := strings.TrimSpace(os.Getenv("S2O_SERVER_CONFIG")); p != "" {
		return p
	}
	return "/etc/s2o-server/config.yaml"
}

func emitJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func failf(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "s2o-server: "+format+"\n", args...)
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
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	cfg, err := ingest.LoadConfig(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	limits := cfg.BundleLimits()
	out := map[string]any{
		"valid":              true,
		"config_path":        cfg.ConfigPath,
		"device_id":          cfg.DeviceID,
		"device_name":        cfg.DeviceName,
		"timezone":           cfg.Timezone,
		"serve_root":         cfg.ServeRoot,
		"state_db":           cfg.StateDB,
		"archive_dir":        cfg.ArchiveDir,
		"quarantine_dir":     cfg.QuarantineDir,
		"work_dir":           cfg.WorkDir,
		"max_bundle_bytes":   limits.MaxBundleBytes,
		"max_unpacked_bytes": limits.MaxUnpackedBytes,
		"max_file_bytes":     limits.MaxFileBytes,
		"max_files":          limits.MaxFiles,
	}
	if *asJSON {
		emitJSON(out)
		return 0
	}
	fmt.Printf("config: %s\n", cfg.ConfigPath)
	fmt.Printf("device: %s (%s)\n", cfg.DeviceID, cfg.DeviceName)
	fmt.Printf("timezone: %s\n", cfg.Timezone)
	fmt.Printf("serve_root: %s\n", cfg.ServeRoot)
	fmt.Printf("state_db: %s\n", cfg.StateDB)
	fmt.Printf("archive_dir: %s\n", cfg.ArchiveDir)
	fmt.Printf("quarantine_dir: %s\n", cfg.QuarantineDir)
	fmt.Printf("work_dir: %s\n", cfg.WorkDir)
	fmt.Printf("limits: max_bundle=%d max_unpacked=%d max_file=%d max_files=%d\n", limits.MaxBundleBytes, limits.MaxUnpackedBytes, limits.MaxFileBytes, limits.MaxFiles)
	return 0
}

func openServer(configPath string) (*ingest.Config, *store.Store, *ingest.Ingester, error) {
	cfg, err := ingest.LoadConfig(configPath)
	if err != nil {
		return nil, nil, nil, err
	}
	st, err := store.Open(cfg.StateDB)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open state db: %w", err)
	}
	ing, err := ingest.New(cfg, st)
	if err != nil {
		_ = st.Close()
		return nil, nil, nil, fmt.Errorf("init ingest: %w", err)
	}
	return cfg, st, ing, nil
}

func cmdIngest(args []string) int {
	fs := newFlagSet("ingest")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	once := fs.Bool("once", false, "scan inbox once and exit")
	device := fs.String("device", "", "only scan one device id")
	interval := fs.Duration("interval", 30*time.Second, "poll interval when --once is not set")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	if *interval <= 0 {
		return failf("--interval must be positive")
	}
	_, st, ing, err := openServer(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	defer st.Close()

	runOnce := func() (ingest.Summary, error) {
		return ing.Run(context.Background(), ingest.Options{DeviceID: *device})
	}
	report := func(sum ingest.Summary) {
		if *asJSON {
			emitJSON(sum)
			return
		}
		fmt.Printf("ingest: scanned=%d archived=%d duplicates=%d quarantined=%d files=%d blobs=%d jobs=%d\n",
			sum.Scanned, sum.Archived, sum.Duplicates, sum.Quarantined, sum.Files, sum.Blobs, sum.Jobs)
		for _, item := range sum.Items {
			if item.Error != "" {
				fmt.Printf("  %s %s/%s: %s (%s)\n", item.Status, item.DeviceID, item.File, item.Error, item.BundleSHA256)
			} else {
				fmt.Printf("  %s %s/%s batch=%d\n", item.Status, item.DeviceID, item.File, item.BatchID)
			}
		}
	}

	if *once {
		sum, err := runOnce()
		if err != nil {
			return failf("ingest: %v", err)
		}
		report(sum)
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Run immediately, then poll until signaled.
	for {
		sum, err := ing.Run(ctx, ingest.Options{DeviceID: *device})
		if err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(os.Stderr, "s2o-server: ingest: %v\n", err)
		} else if err == nil {
			report(sum)
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(*interval):
		}
	}
}

func openProcessor(configPath string) (*ingest.Config, *store.Store, *ingest.Ingester, *center.Processor, error) {
	cfg, st, ing, err := openServer(configPath)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	proc, err := center.NewProcessor(cfg, st)
	if err != nil {
		_ = st.Close()
		return nil, nil, nil, nil, err
	}
	return cfg, st, ing, proc, nil
}

func reportProcess(sum center.Summary) {
	for _, jr := range sum.Jobs {
		if jr.Error != "" {
			fmt.Printf("  %s batch=%d device=%s attempt=%d: %s\n", jr.Status, jr.BatchID, jr.DeviceID, jr.Attempts, jr.Error)
			continue
		}
		files, sources := 0, 0
		if jr.Result != nil {
			files, sources = jr.Result.Files, jr.Result.Sources
		}
		fmt.Printf("  %s batch=%d device=%s files=%d sources=%d\n", jr.Status, jr.BatchID, jr.DeviceID, files, sources)
	}
}

func cmdProcess(args []string) int {
	fs := newFlagSet("process")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	once := fs.Bool("once", false, "process ready jobs once and exit")
	batchID := fs.Int64("batch", 0, "explicitly process one ingest batch id")
	force := fs.Bool("force", false, "with --batch, reprocess even if the job already succeeded")
	interval := fs.Duration("interval", 30*time.Second, "poll interval when --once is not set")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	if *interval <= 0 {
		return failf("--interval must be positive")
	}
	if *batchID < 0 {
		return failf("--batch must be non-negative")
	}
	_, st, _, proc, err := openProcessor(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	defer st.Close()

	if *batchID > 0 {
		jr, err := proc.ProcessBatch(context.Background(), *batchID, *force)
		if *asJSON {
			emitJSON(jr)
		} else if err != nil {
			fmt.Printf("process batch=%d device=%s status=%s error=%s\n", jr.BatchID, jr.DeviceID, jr.Status, jr.Error)
		} else {
			fmt.Printf("process batch=%d device=%s status=%s\n", jr.BatchID, jr.DeviceID, jr.Status)
		}
		if err != nil {
			return failf("process: %v", err)
		}
		return 0
	}

	runOnce := func() (center.Summary, error) {
		return proc.Process(context.Background(), 0)
	}
	report := func(sum center.Summary) {
		if *asJSON {
			emitJSON(sum)
			return
		}
		fmt.Printf("process: recovered=%d claimed=%d succeeded=%d retried=%d failed=%d\n",
			sum.Recovered, sum.Claimed, sum.Succeeded, sum.Retried, sum.Failed)
		reportProcess(sum)
	}
	if *once {
		sum, err := runOnce()
		if err != nil {
			return failf("process: %v", err)
		}
		report(sum)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		sum, err := proc.Process(ctx, 0)
		if err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(os.Stderr, "s2o-server: process: %v\n", err)
		} else if err == nil {
			report(sum)
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(*interval):
		}
	}
}

type runSummary struct {
	Ingest         ingest.Summary               `json:"ingest"`
	Process        center.Summary               `json:"process"`
	FailedTagRetry *center.FailedTagRetryResult `json:"failed_tag_retry,omitempty"`
}

func cmdRetitle(args []string) int {
	fs := newFlagSet("retitle")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	device := fs.String("device", "", "device id owning the session")
	session := fs.String("session", "", "session id, source id or prefix")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	if strings.TrimSpace(*device) == "" {
		return failf("--device is required")
	}
	if strings.TrimSpace(*session) == "" {
		return failf("--session is required")
	}
	_, st, _, proc, err := openProcessor(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	defer st.Close()
	res, syncRes, err := proc.RetitleDeviceSession(context.Background(), strings.TrimSpace(*device), strings.TrimSpace(*session))
	if *asJSON {
		emitJSON(map[string]any{"retitle": res, "sync": syncRes, "error": errorString(err)})
	} else if err != nil {
		fmt.Printf("retitle error: %v\n", err)
	} else {
		fmt.Printf("retitle session=%d source_id=%s\n  old=%s\n  new=%s\n  raw_note=%s\n", res.SessionID, res.SourceID, res.OldTitle, res.NewTitle, res.RawPath)
		if syncRes != nil {
			fmt.Printf("  sync=%s\n", syncRes.Status)
		}
	}
	if err != nil {
		return failf("retitle: %v", err)
	}
	return 0
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func openAppCLI(configPath string) (*ingest.Config, *store.Store, *app.App, error) {
	cfg, st, _, err := openServer(configPath)
	if err != nil {
		return nil, nil, nil, err
	}
	appCfg, err := center.BuildAppConfig(cfg, cfg.DeviceID, nil)
	if err != nil {
		_ = st.Close()
		return nil, nil, nil, err
	}
	a, err := app.OpenWithStore(appCfg, cfg.StateDB, st)
	if err != nil {
		_ = st.Close()
		return nil, nil, nil, err
	}
	return cfg, st, a, nil
}

func cmdTaxonomy(args []string) int {
	if len(args) == 0 || args[0] != "sync" {
		return failf("usage: s2o-server taxonomy sync --config <path> [--json]")
	}
	fs := newFlagSet("taxonomy sync")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args[1:]); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	_, st, a, err := openAppCLI(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	defer st.Close()
	res, err := a.SyncTaxonomy(context.Background())
	if *asJSON {
		emitJSON(map[string]any{"result": res, "error": errorString(err)})
	} else if err != nil {
		fmt.Printf("taxonomy sync error: %v\n", err)
	} else {
		fmt.Printf("taxonomy sync: version=%s entries=%d\n", res.Version, res.Counts["stored_entries"])
		for k, v := range res.Counts {
			fmt.Printf("  %s=%d\n", k, v)
		}
		for _, warn := range res.Warnings {
			fmt.Printf("  warning: %s\n", warn)
		}
	}
	if err != nil {
		return failf("taxonomy sync: %v", err)
	}
	return 0
}

type tagRebuildItem struct {
	*app.RetagResult
	Error string `json:"error,omitempty"`
}

func cmdTags(args []string) int {
	if len(args) == 0 || args[0] != "rebuild" {
		return failf("usage: s2o-server tags rebuild --config <path> (--all | --session <id>) [--json]")
	}
	fs := newFlagSet("tags rebuild")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	sessionKey := fs.String("session", "", "session id, source id or prefix")
	all := fs.Bool("all", false, "rebuild every stored session")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args[1:]); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	if *all == (strings.TrimSpace(*sessionKey) != "") {
		return failf("exactly one of --all or --session is required")
	}
	_, st, a, err := openAppCLI(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	defer st.Close()
	var items []tagRebuildItem
	if *all {
		sessions, lerr := st.ListSessions()
		if lerr != nil {
			return failf("list sessions: %v", lerr)
		}
		for _, sess := range sessions {
			res, rerr := a.RebuildSessionTagsByID(context.Background(), sess.ID, true)
			item := tagRebuildItem{RetagResult: res}
			if rerr != nil {
				item.Error = rerr.Error()
			}
			items = append(items, item)
		}
	} else {
		res, rerr := a.RebuildSessionTags(context.Background(), strings.TrimSpace(*sessionKey), true)
		item := tagRebuildItem{RetagResult: res}
		if rerr != nil {
			item.Error = rerr.Error()
		}
		items = append(items, item)
	}
	failed := 0
	for _, item := range items {
		if item.Error != "" {
			failed++
		}
	}
	if *asJSON {
		emitJSON(map[string]any{"items": items, "failed": failed})
	} else {
		for _, item := range items {
			if item.Error != "" {
				fmt.Printf("tags rebuild session=%d error=%s\n", item.SessionID, item.Error)
				continue
			}
			calls := 0
			if item.Generation != nil {
				calls = item.Generation.LLMCalls
			}
			fmt.Printf("tags rebuild session=%d tags=%d changed=%v llm_calls=%d\n", item.SessionID, len(item.Tags), item.Changed, calls)
		}
	}
	if failed > 0 {
		return failf("tags rebuild: %d session(s) failed", failed)
	}
	return 0
}

func cmdRun(args []string) int {
	fs := newFlagSet("run")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	once := fs.Bool("once", false, "run ingest and process once and exit")
	device := fs.String("device", "", "only ingest one device id")
	interval := fs.Duration("interval", 30*time.Second, "poll interval when --once is not set")
	errorRetryInterval := fs.Duration("error-retry-interval", 0, "override process.failed_tag_retry_minutes from config (0 uses config)")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	if *interval <= 0 {
		return failf("--interval must be positive")
	}
	if *errorRetryInterval < 0 {
		return failf("--error-retry-interval must not be negative")
	}
	cfg, st, ing, proc, err := openProcessor(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	defer st.Close()
	retryInterval := time.Duration(cfg.Process.FailedTagRetryMinutes) * time.Minute
	if *errorRetryInterval > 0 {
		retryInterval = *errorRetryInterval
	}

	lastErrorRetry := time.Time{}
	runOnce := func(ctx context.Context) (runSummary, error) {
		var sum runSummary
		ingSum, err := ing.Run(ctx, ingest.Options{DeviceID: *device})
		if err != nil {
			return sum, fmt.Errorf("ingest: %w", err)
		}
		sum.Ingest = ingSum
		procSum, err := proc.Process(ctx, 0)
		if err != nil {
			return sum, fmt.Errorf("process: %w", err)
		}
		sum.Process = procSum
		if retryInterval > 0 && (lastErrorRetry.IsZero() || time.Since(lastErrorRetry) >= retryInterval) {
			lastErrorRetry = time.Now()
			tagRes, terr := proc.RetryFailedTags(ctx)
			sum.FailedTagRetry = &tagRes
			if terr != nil {
				return sum, fmt.Errorf("retry failed tags: %w", terr)
			}
		}
		return sum, nil
	}
	report := func(sum runSummary) {
		if *asJSON {
			emitJSON(sum)
			return
		}
		fmt.Printf("run: ingest scanned=%d archived=%d duplicates=%d quarantined=%d jobs=%d; process claimed=%d succeeded=%d retried=%d failed=%d\n",
			sum.Ingest.Scanned, sum.Ingest.Archived, sum.Ingest.Duplicates, sum.Ingest.Quarantined, sum.Ingest.Jobs,
			sum.Process.Claimed, sum.Process.Succeeded, sum.Process.Retried, sum.Process.Failed)
		if sum.FailedTagRetry != nil && sum.FailedTagRetry.Attempted > 0 {
			fmt.Printf("retry failed tags: attempted=%d succeeded=%d failed=%d\n",
				sum.FailedTagRetry.Attempted, sum.FailedTagRetry.Succeeded, sum.FailedTagRetry.Failed)
		}
		reportProcess(sum.Process)
	}
	if *once {
		sum, err := runOnce(context.Background())
		if err != nil {
			return failf("%v", err)
		}
		report(sum)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	for {
		sum, err := runOnce(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintf(os.Stderr, "s2o-server: run: %v\n", err)
		} else if err == nil {
			report(sum)
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(*interval):
		}
	}
}

func cmdStatus(args []string) int {
	fs := newFlagSet("status")
	configPath := fs.String("config", defaultConfigPath(), "server config path")
	asJSON := fs.Bool("json", false, "JSON output")
	if help, err := parse(fs, args); err != nil {
		return failf("%v", err)
	} else if help {
		printHelp(os.Stdout)
		return 0
	}
	cfg, err := ingest.LoadConfig(*configPath)
	if err != nil {
		return failf("%v", err)
	}
	st, err := store.Open(cfg.StateDB)
	if err != nil {
		return failf("open state db: %w", err)
	}
	defer st.Close()
	batches, err := st.ListIngestBatches()
	if err != nil {
		return failf("list batches: %v", err)
	}
	raw, err := st.ListRawFiles("")
	if err != nil {
		return failf("list raw files: %v", err)
	}
	blobs, err := st.ListRawBlobs()
	if err != nil {
		return failf("list raw blobs: %v", err)
	}
	jobs, err := st.ListProcessJobs("")
	if err != nil {
		return failf("list jobs: %v", err)
	}
	devices, err := st.ListDevices()
	if err != nil {
		return failf("list devices: %v", err)
	}
	jobCounts := map[string]int{}
	for _, j := range jobs {
		jobCounts[j.Status]++
	}
	out := map[string]any{
		"config_path": cfg.ConfigPath,
		"device_id":   cfg.DeviceID,
		"state_db":    cfg.StateDB,
		"batches":     len(batches),
		"raw_files":   len(raw),
		"raw_blobs":   len(blobs),
		"jobs":        len(jobs),
		"job_status":  jobCounts,
		"devices":     len(devices),
		"batch_list":  batches,
		"device_list": devices,
	}
	if *asJSON {
		emitJSON(out)
		return 0
	}
	fmt.Printf("config: %s\n", cfg.ConfigPath)
	fmt.Printf("state_db: %s\n", cfg.StateDB)
	fmt.Printf("batches: %d raw_files: %d raw_blobs: %d jobs: %d devices: %d\n", len(batches), len(raw), len(blobs), len(jobs), len(devices))
	for status, n := range jobCounts {
		fmt.Printf("jobs[%s]: %d\n", status, n)
	}
	for _, d := range devices {
		fmt.Printf("device: %s (%s) last_seen=%s last_slot=%s\n", d.DeviceID, d.DeviceName, d.LastSeenAt, d.LastSlot)
	}
	return 0
}
