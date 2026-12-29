package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/app"
	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/platform"
	"github.com/flyhigao/session2obesidian/internal/redact"
	"github.com/flyhigao/session2obesidian/internal/store"
)

const version = "0.4.0-p1"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		printHelp()
		return 0
	}
	if args[0] == "version" || args[0] == "--version" || args[0] == "-v" {
		fmt.Println("s2o", version)
		return 0
	}
	cmd := args[0]
	rest := args[1:]
	var code int
	switch cmd {
	case "init":
		code = cmdInit(rest)
	case "scan":
		code = cmdScan(rest)
	case "history":
		code = cmdHistory(rest)
	case "retitle":
		code = cmdRetitle(rest)
	case "override":
		code = cmdOverride(rest)
	case "sync":
		code = cmdSync(rest)
	case "status":
		code = cmdStatus(rest)
	case "schedule":
		code = cmdSchedule(rest)
	case "activity":
		code = cmdActivity(rest)
	case "transfer":
		code = cmdTransfer(rest)
	case "rebuild":
		code = cmdRebuild(rest)
	case "fork":
		code = cmdFork(rest)
	case "rules":
		code = cmdRules(rest)
	case "enhance":
		code = cmdEnhance(rest)
	case "backfill":
		code = cmdBackfill(rest)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", cmd)
		printHelp()
		return 2
	}
	return code
}

func printHelp() {
	fmt.Print(`s2o - Session2Obsidian P1

Usage:
  s2o init --vault <absolute-path> --project <name>=<path> [options]
  s2o scan [--preview] [--scheduled] [--strict] [--config <path>] [--json]
  s2o history preview --session <id> [--config <path>] [--json]
  s2o history approve --session <id> [--config <path>] [--json]
  s2o retitle --session <id> [--config <path>] [--json]
  s2o override --session <id> --message <id|seq> [--action exclude|include|clear] [--reason text]
               [--config <path>] [--json]
  s2o override --session <id> --concept <concept-id> [--action include|exclude|clear] [--reason text]
               [--config <path>] [--json]
  s2o activity confirm --session <id> [--reason text] [--config <path>] [--json]
  s2o activity allow-idle --session <id> --reason text [--config <path>] [--json]
  s2o transfer --session <id> --to-device <id> --to-install <id> [--reason text] [--confirm]
               [--old-device-offline --offline-ack-old] [--config <path>] [--json]
  s2o rebuild [--preview] [--confirm] [--backup <path>] [--config <path>] [--json]
  s2o fork list [--config <path>] [--json]
  s2o fork grant --session <fork-source> --parent <session> --exclude <n> --reason text [--config <path>] [--json]
  s2o fork revoke --session <fork-source> [--config <path>] [--json]
  s2o rules check [--config <path>] [--json]
  s2o enhance run --session <id> [--config <path>] [--json]
  s2o enhance list --session <id> [--config <path>] [--json]
  s2o enhance approve --session <id> [--concept <id>] [--relation <id>] [--reason text] [--config <path>] [--json]
  s2o enhance reject --session <id> [--concept <id>] [--relation <id>] [--reason text] [--config <path>] [--json]
  s2o backfill [--preview] [--confirm] [--scope all|<session-id>] [--model] [--config <path>] [--json]
  s2o schedule status [--config <path>] [--json]
  s2o schedule enable [--apply] [--interval <minutes>] [--idle <minutes>] [--strict] [--config <path>] [--json]
  s2o schedule disable [--apply] [--config <path>] [--json]
  s2o sync [--message <text>] [--config <path>] [--json]
  s2o status [--config <path>] [--json]

init options:
  --name <device-name>       Device name (default: hostname[-<static-ip>])
  --timezone <IANA-zone>     Timezone (default: auto-detected)
  --vault-repo <path>        Alias for --vault
  --raw-dir <relative-path>  Raw notes directory inside vault (default: raw-sessions)
  --pi-root <path>           Pi sessions root (default: PI_CODING_AGENT_SESSION_DIR or ~/.pi/agent/sessions)
  --dsh-home <path>          DSH home (default: DSH_HOME or ~/.dsh); repeatable for backup roots
  --agent-dump <path>        agent-dump binary path (default: PATH or ~/.local/bin/agent-dump)
  --project <name>=<path>    Project mapping; repeatable
  --project-note <name>=<rel-path>  Override project note path; repeatable
  --tech <list>              Extra technology stack, comma separated; repeatable
  --remote <name|url|path>   Git remote (default: origin)
  --branch <name>            Git branch (default: main)
  --git-name <name>          Git user.name for local commits
  --git-email <email>        Git user.email for local commits
  --force                    Replace existing config.yaml
  --config <path>            Config path (default: $XDG_CONFIG_HOME/s2o/config.yaml or ~/.config/s2o/config.yaml)
  --json                     JSON output

P0 manual scans auto-archive non-empty main sessions. P1 scheduled scans
(--scheduled, normally run by the user-level timer) apply closed/idle gating.
"schedule enable" and "schedule disable" are dry-run unless --apply is given.
transfer/rebuild preview is read-only; rebuild --confirm backs up the database
before replacing only derived index rows. fork grants are local-only explicit
authorization and never recovered from note metadata. rules check is read-only.
enhance requires explicit enhancement.enabled and consent_generation; model output is
only a suggestion and must cite existing messages/concepts, never replaces local evidence.
backfill preview is read-only; --confirm re-renders resumable runs under the current
vocabulary (optionally --model within the daily budget).
Git sync never initializes remotes, resets, or force-pushes. When git.auto_publish is true,
non-preview scans also publish and retry pending transactions (including scans with no new
sessions) using bounded fetch/rebase retries; --scheduled uses the same path after gating.
`)
}

type argMap struct {
	vals map[string][]string
	b    map[string]bool
	pos  []string
}

func parseArgs(args []string, valueFlags, boolFlags []string) (*argMap, error) {
	values := map[string]bool{}
	for _, f := range valueFlags {
		values[f] = true
	}
	bools := map[string]bool{}
	for _, f := range boolFlags {
		bools[f] = true
	}
	out := &argMap{vals: map[string][]string{}, b: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out.pos = append(out.pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			out.pos = append(out.pos, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		val := ""
		hasEq := false
		if idx := strings.Index(name, "="); idx >= 0 {
			val = name[idx+1:]
			name = name[:idx]
			hasEq = true
		}
		if bools[name] {
			if hasEq {
				out.b[name] = val == "true" || val == "1" || val == "yes"
			} else {
				out.b[name] = true
			}
			continue
		}
		if !values[name] {
			return nil, fmt.Errorf("unknown option --%s", name)
		}
		if !hasEq {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("option --%s requires a value", name)
			}
			i++
			val = args[i]
		}
		out.vals[name] = append(out.vals[name], val)
	}
	return out, nil
}

func (a *argMap) get(name string) string {
	v := a.vals[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

func (a *argMap) all(name string) []string { return a.vals[name] }

func (a *argMap) boolean(name string) bool { return a.b[name] }

func emitJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func failf(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "s2o: "+format+"\n", args...)
	return 1
}

func failErr(err error) int {
	if errors.Is(err, platform.ErrLocked) {
		fmt.Fprintf(os.Stderr, "s2o: %v (another s2o task is running; retry later)\n", err)
		return 3
	}
	return failf("%v", err)
}

func nestedFlags(args []string, valueFlags, boolFlags []string) (*argMap, error) {
	// Support global --config placed before a nested subcommand.
	var pre []string
	i := 0
	for i < len(args) {
		if args[i] == "--config" && i+1 < len(args) {
			pre = append(pre, args[i], args[i+1])
			i += 2
			continue
		}
		break
	}
	return parseArgs(append(pre, args[i:]...), valueFlags, boolFlags)
}

func cmdInit(args []string) int {
	am, err := parseArgs(args, []string{"config", "name", "device-name", "timezone", "vault", "vault-repo", "raw-dir", "pi-root", "dsh-home", "agent-dump", "project", "project-note", "tech", "remote", "branch", "git-name", "git-email"}, []string{"force", "json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	deviceName := am.get("name")
	if deviceName == "" {
		deviceName = am.get("device-name")
	}
	vault := am.get("vault")
	if vault == "" {
		vault = am.get("vault-repo")
	}
	noteOverrides := map[string]string{}
	for _, spec := range am.all("project-note") {
		idx := strings.Index(spec, "=")
		if idx <= 0 || idx == len(spec)-1 {
			return failf("invalid --project-note %q (want name=relative-path.md)", spec)
		}
		noteOverrides[strings.TrimSpace(spec[:idx])] = strings.TrimSpace(spec[idx+1:])
	}
	var projects []config.Project
	for _, spec := range am.all("project") {
		idx := strings.Index(spec, "=")
		if idx <= 0 || idx == len(spec)-1 {
			return failf("invalid --project %q (want name=absolute-path)", spec)
		}
		name := strings.TrimSpace(spec[:idx])
		p := strings.TrimSpace(spec[idx+1:])
		abs, err := filepath.Abs(p)
		if err != nil {
			return failf("resolve project path %q: %v", p, err)
		}
		pr := config.Project{Name: name, Path: abs, ProjectNote: noteOverrides[name]}
		projects = append(projects, pr)
	}
	if len(projects) == 0 {
		return failf("init requires at least one --project <name>=<path>")
	}
	var tech []string
	for _, t := range am.all("tech") {
		for _, part := range strings.Split(t, ",") {
			if s := strings.TrimSpace(part); s != "" {
				tech = append(tech, s)
			}
		}
	}
	dshHomes := am.all("dsh-home")
	dshPrimary := ""
	var dshExtras []string
	if len(dshHomes) > 0 {
		dshPrimary = dshHomes[0]
		dshExtras = append(dshExtras, dshHomes[1:]...)
	}
	opts := app.InitOptions{
		ConfigPath:     cfgPath,
		DeviceName:     deviceName,
		Timezone:       am.get("timezone"),
		VaultRepo:      vault,
		RawSessionsDir: am.get("raw-dir"),
		PiRoot:         am.get("pi-root"),
		DshHome:        dshPrimary,
		DshHomes:       dshExtras,
		AgentDump:      am.get("agent-dump"),
		Projects:       projects,
		TechStack:      tech,
		Git: config.GitConfig{
			Remote:    am.get("remote"),
			Branch:    am.get("branch"),
			UserName:  am.get("git-name"),
			UserEmail: am.get("git-email"),
		},
		Force: am.boolean("force"),
	}
	res, err := app.Init(opts)
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("Initialized s2o\n")
	fmt.Printf("  config:            %s\n", res.ConfigPath)
	fmt.Printf("  state db:          %s\n", res.DBPath)
	fmt.Printf("  vocabulary:        %s\n", res.VocabPath)
	fmt.Printf("  vault repo:        %s\n", res.VaultRepo)
	fmt.Printf("  baseline at:       %s\n", res.BaselineAt)
	fmt.Printf("  baseline main:     %d\n", res.BaselineMain)
	fmt.Printf("  pending history:   %d\n", res.PendingHistory)
	fmt.Printf("  duplicates:        resolved=%d blacklisted=%d skipped_empty=%d skipped_few_user_messages=%d\n", res.DuplicatesResolved, res.Blacklisted, res.SkippedEmpty, res.SkippedFewUserMsgs)
	if len(res.Kinds) > 0 {
		var keys []string
		for k := range res.Kinds {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Printf("  source kinds:")
		for _, k := range keys {
			fmt.Printf(" %s=%d", k, res.Kinds[k])
		}
		fmt.Println()
	}
	if len(res.Issues) > 0 {
		fmt.Printf("  issues:            %d\n", len(res.Issues))
		for _, is := range res.Issues {
			fmt.Printf("    - [%s] %s: %s\n", is.Agent, is.Path, is.Error)
		}
	}
	fmt.Printf("No raw notes were created. Run `s2o scan --preview` for new sessions and `s2o history preview --session <id>` for pending history.\n")
	return 0
}

func cmdScan(args []string) int {
	am, err := parseArgs(args, []string{"config"}, []string{"preview", "json", "help", "scheduled", "strict"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	preview := am.boolean("preview")
	scheduled := am.boolean("scheduled")
	var a *app.App
	if preview {
		a, err = app.OpenReadOnly(cfgPath)
	} else {
		a, err = app.Open(cfgPath)
	}
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	if scheduled && !preview && !a.Cfg.Schedule.Enabled {
		return failf("schedule is disabled; run `s2o schedule enable --apply` first (or use manual `s2o scan`)")
	}
	if am.boolean("strict") {
		a.Cfg.Activity.Strict = true
	}
	res, err := a.ScanWithOptions(preview, app.ScanOptions{Scheduled: scheduled})
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	mode := "scan"
	if preview {
		mode = "scan --preview (read-only, nothing written)"
	}
	if scheduled {
		mode += " [scheduled activity gating]"
	}
	fmt.Printf("%s\n", mode)
	fmt.Printf("  baseline_at=%s main=%d scanned=%d\n", res.BaselineAt, res.Main, res.Scanned)
	fmt.Printf("  archived=%d updated=%d unchanged=%d pending_history=%d conflicts=%d\n", res.Archived, res.Updated, res.Unchanged, res.PendingHistory, res.Conflicts)
	fmt.Printf("  duplicates_resolved=%d blacklisted=%d skipped_empty=%d skipped_few_user_messages=%d\n", res.DuplicatesResolved, res.Blacklisted, res.SkippedEmpty, res.SkippedFewUserMsgs)
	if res.Scheduled {
		st := res.ActivityCounts
		fmt.Printf("  activity: observing=%d active=%d idle=%d closed=%d waiting_activity=%d waiting_strict=%d review=%d\n", st[store.ActivityObserving], st[store.ActivityActive], st[store.ActivityIdle], st[store.ActivityClosed], res.WaitingActivity, res.WaitingStrict, res.ActivityReview)
	}
	if len(res.SkippedKinds) > 0 {
		var keys []string
		for k := range res.SkippedKinds {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Printf("  skipped non-main:")
		for _, k := range keys {
			fmt.Printf(" %s=%d", k, res.SkippedKinds[k])
		}
		fmt.Println()
	}
	if len(res.ProjectNotesChanged) > 0 {
		fmt.Printf("  project notes changed: %s\n", strings.Join(res.ProjectNotesChanged, ", "))
	}
	if len(res.Issues) > 0 {
		fmt.Printf("  issues (%d):\n", len(res.Issues))
		for _, is := range res.Issues {
			id := is.SourceID
			if id == "" {
				id = is.Path
			}
			fmt.Printf("    - [%s] %s: %s\n", is.Agent, id, is.Message)
		}
	}
	if preview {
		fmt.Printf("Preview only: no notes, database rows, commits or network operations were changed.\n")
	}
	return 0
}

func cmdRetitle(args []string) int {
	am, err := parseArgs(args, []string{"config", "session"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	key := am.get("session")
	if key == "" && len(am.pos) > 0 {
		key = am.pos[0]
	}
	if key == "" {
		return failf("retitle requires --session <id>")
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	res, err := a.RetitleSession(key)
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("Retitled session %d (%s/%s)\n", res.SessionID, res.Agent, res.SourceID)
	fmt.Printf("  old_title: %s\n", res.OldTitle)
	fmt.Printf("  new_title: %s\n", res.NewTitle)
	fmt.Printf("  raw_note:  %s (changed=%t)\n", res.RawPath, res.Changed)
	if res.ProjectNotePath != "" {
		fmt.Printf("  project_note: %s (changed=%t)\n", res.ProjectNotePath, res.ProjectNoteChanged)
	}
	return 0
}

func cmdHistory(args []string) int {
	if len(args) == 0 {
		return failf("usage: s2o history preview|approve --session <id>")
	}
	sub := args[0]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printHelp()
		return 0
	}
	if sub != "preview" && sub != "approve" {
		return failf("unknown history subcommand %q (want preview or approve)", sub)
	}
	am, err := nestedFlags(args[1:], []string{"config", "session"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	key := am.get("session")
	if key == "" && len(am.pos) > 0 {
		key = am.pos[0]
	}
	if key == "" {
		return failf("history %s requires --session <id>", sub)
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	if sub == "preview" {
		a, err := app.OpenReadOnly(cfgPath)
		if err != nil {
			return failf("%v", err)
		}
		defer a.Close()
		p, err := a.HistoryPreview(key)
		if err != nil {
			return failf("%v", err)
		}
		if am.boolean("json") {
			emitJSON(p)
			return 0
		}
		fmt.Printf("History preview (read-only)\n")
		fmt.Printf("  session=%d agent=%s source_id=%s status=%s\n", p.SessionID, p.Agent, p.SourceID, p.Status)
		fmt.Printf("  project=%s title=%s started_at=%s\n", p.Project, p.Title, p.StartedAt)
		fmt.Printf("  snapshot_hash=%s\n", p.SnapshotHash)
		if p.StoredSourceHash != "" && p.SourceChanged {
			fmt.Printf("  source_changed=true stored_source_hash=%s\n", p.StoredSourceHash)
		}
		if p.AlreadyApproved {
			fmt.Printf("  already_approved=true\n")
		}
		if len(p.RedactionCounts) > 0 {
			fmt.Printf("  redactions=%s\n", redact.FormatCounts(p.RedactionCounts))
		}
		if p.Notice != "" {
			fmt.Printf("  notice: %s\n", p.Notice)
		}
		fmt.Printf("  messages=%d excluded=%d\n", len(p.Messages), p.ExcludedCount)
		for _, m := range p.Messages {
			flags := ""
			if m.Excluded {
				flags = " [excluded]"
			} else if m.AlwaysInclude {
				flags = " [always-included]"
			}
			fmt.Printf("    [%d] %s id=%s%s: %s\n", m.Seq, m.Role, m.ID, flags, strings.ReplaceAll(m.Text, "\n", "\\n"))
		}
		if len(p.Knowledge) > 0 {
			fmt.Printf("  knowledge:\n")
			for _, m := range p.Knowledge {
				fmt.Printf("    - %s (%s)\n", m.Concept.Name, m.Concept.ID)
			}
		}
		return 0
	}
	// approve writes
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	res, err := a.HistoryApprove(key)
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	if res.AlreadyApproved {
		fmt.Printf("Session %d is already approved for snapshot %s\n", res.SessionID, res.SnapshotHash)
		fmt.Printf("  raw note: %s\n", res.RawPath)
		return 0
	}
	fmt.Printf("Approved history session %d (%s/%s)\n", res.SessionID, res.Agent, res.SourceID)
	fmt.Printf("  snapshot_hash: %s\n", res.SnapshotHash)
	fmt.Printf("  raw note:      %s\n", res.RawPath)
	fmt.Printf("  messages:      %d (excluded %d)\n", res.MessageCount, res.ExcludedCount)
	if len(res.Concepts) > 0 {
		fmt.Printf("  concepts:      %s\n", strings.Join(res.Concepts, ", "))
	}
	if res.ProjectNotePath != "" {
		if res.ProjectNoteError != "" {
			fmt.Printf("  project note warning: %s\n", res.ProjectNoteError)
		} else {
			fmt.Printf("  project note:  %s (changed=%v)\n", res.ProjectNotePath, res.ProjectNoteChanged)
		}
	}
	return 0
}

func cmdOverride(args []string) int {
	am, err := parseArgs(args, []string{"config", "session", "message", "concept", "action", "reason"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	// Positional fallbacks: override <session> <message> [action]
	pos := am.pos
	session := am.get("session")
	if session == "" && len(pos) > 0 {
		session = pos[0]
		pos = pos[1:]
	}
	msg := am.get("message")
	concept := am.get("concept")
	action := am.get("action")
	if msg == "" && concept == "" && len(pos) > 0 {
		msg = pos[0]
		pos = pos[1:]
	}
	if action == "" && concept == "" && len(pos) > 0 {
		action = pos[0]
	}
	if session == "" {
		return failf("override requires --session <id>")
	}
	if msg == "" && concept == "" {
		return failf("override requires --message <id|seq> or --concept <concept-id>")
	}
	if msg != "" && concept != "" {
		return failf("override accepts either --message or --concept, not both")
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	var res *app.OverrideResult
	if concept != "" {
		res, err = a.OverrideConcept(session, concept, action, am.get("reason"))
	} else {
		res, err = a.OverrideMessage(session, msg, action, am.get("reason"))
	}
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("Override saved\n")
	fmt.Printf("  session=%d %s/%s kind=%s target=%s action=%s\n", res.SessionID, res.Agent, res.SourceID, res.Kind, res.Target, res.Action)
	fmt.Printf("  status=%s note_updated=%v\n", res.Status, res.NoteUpdated)
	if res.RawPath != "" {
		fmt.Printf("  raw note: %s\n", res.RawPath)
	}
	if res.ProjectNoteError != "" {
		fmt.Printf("  project note warning: %s\n", res.ProjectNoteError)
	}
	return 0
}

func cmdSync(args []string) int {
	am, err := parseArgs(args, []string{"config", "message"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	res, err := a.Sync(context.Background(), am.get("message"))
	if err != nil {
		if res != nil {
			if am.boolean("json") {
				emitJSON(res)
			} else {
				fmt.Fprintf(os.Stderr, "sync failed (txn=%d status=%s commit=%s)\n", res.TxnID, res.Status, res.Commit)
			}
		}
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("Sync complete\n")
	fmt.Printf("  txn: %d status=%s\n", res.TxnID, res.Status)
	if res.Commit != "" {
		fmt.Printf("  commit: %s\n", res.Commit)
	}
	fmt.Printf("  committed=%v pushed=%v pulled=%v\n", res.Committed, res.Pushed, res.Pulled)
	if res.Message != "" {
		fmt.Printf("  message: %s\n", res.Message)
	}
	fmt.Printf("  managed paths: %d\n", len(res.Paths))
	return 0
}

func cmdStatus(args []string) int {
	am, err := parseArgs(args, []string{"config"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.OpenReadOnly(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	res, err := a.Status()
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("s2o status\n")
	fmt.Printf("  device=%s timezone=%s\n", res.DeviceName, res.Timezone)
	fmt.Printf("  vault=%s\n", res.VaultRepo)
	fmt.Printf("  config=%s\n", res.ConfigPath)
	fmt.Printf("  baseline_at=%s\n", res.BaselineAt)
	fmt.Printf("  managed_files=%d\n", res.ManagedFiles)
	var keys []string
	for k := range res.StatusCounts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Printf("  sessions:")
	for _, k := range keys {
		fmt.Printf(" %s=%d", k, res.StatusCounts[k])
	}
	fmt.Println()
	if len(res.PendingHistory) > 0 {
		fmt.Printf("  pending history (%d):\n", len(res.PendingHistory))
		for _, p := range res.PendingHistory {
			fmt.Printf("    - session=%d %s/%s project=%s title=%s started=%s\n", p.ID, p.Agent, p.SourceID, p.Project, p.Title, p.StartedAt)
		}
	}
	if len(res.Conflicts) > 0 {
		fmt.Printf("  conflicts (%d):\n", len(res.Conflicts))
		for _, c := range res.Conflicts {
			fmt.Printf("    - %s\n", c)
		}
	}
	var enhKeys []string
	for k := range res.EnhancementCounts {
		enhKeys = append(enhKeys, k)
	}
	sort.Strings(enhKeys)
	if len(enhKeys) > 0 {
		fmt.Printf("  enhancement:")
		for _, k := range enhKeys {
			fmt.Printf(" %s=%d", k, res.EnhancementCounts[k])
		}
		fmt.Println()
	}
	fmt.Printf("  pending_git_txns=%d\n", res.PendingGitTxns)
	if res.LatestGitTxn != nil {
		t := res.LatestGitTxn
		fmt.Printf("  latest git txn: id=%d kind=%s status=%s commit=%s message=%s\n", t.ID, t.Kind, t.Status, t.CommitID, t.Message)
		if t.Error != "" {
			fmt.Printf("    error: %s\n", strings.ReplaceAll(t.Error, "\n", " | "))
		}
	} else {
		fmt.Printf("  latest git txn: none\n")
	}
	if len(res.ActivityCounts) > 0 {
		fmt.Printf("  activity: observing=%d active=%d idle=%d closed=%d\n", res.ActivityCounts[store.ActivityObserving], res.ActivityCounts[store.ActivityActive], res.ActivityCounts[store.ActivityIdle], res.ActivityCounts[store.ActivityClosed])
		for _, act := range res.Activities {
			if act.NeedsReview || act.IdleAllowed || act.ClosedAt != "" {
				flags := []string{}
				if act.NeedsReview {
					flags = append(flags, "review:"+act.ReviewReason)
				}
				if act.IdleAllowed {
					flags = append(flags, "idle_allowed")
				}
				if act.ClosedAt != "" {
					flags = append(flags, "closed_by:"+act.ClosedBy)
				}
				fmt.Printf("    - %s/%s state=%s %s\n", act.Agent, act.SourceID, act.State, strings.Join(flags, " "))
			}
		}
	}
	if res.Schedule != nil {
		s := res.Schedule
		fmt.Printf("  schedule: enabled=%v installed=%v interval=%dmin idle=%dmin strict=%v backend=%s\n", s.Enabled, s.Installed, s.IntervalMinutes, s.IdleMinutes, s.Strict, s.Backend)
		for _, w := range s.Warnings {
			fmt.Printf("    warning: %s\n", w)
		}
	}
	return 0
}

func cmdSchedule(args []string) int {
	if len(args) == 0 {
		return failf("usage: s2o schedule status|enable|disable [options]")
	}
	sub := args[0]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printHelp()
		return 0
	}
	if sub != "status" && sub != "enable" && sub != "disable" {
		return failf("unknown schedule subcommand %q (want status, enable or disable)", sub)
	}
	var am *argMap
	var err error
	switch sub {
	case "status":
		am, err = nestedFlags(args[1:], []string{"config"}, []string{"json", "help"})
	case "enable":
		am, err = nestedFlags(args[1:], []string{"config", "interval", "idle"}, []string{"apply", "strict", "json", "help"})
	case "disable":
		am, err = nestedFlags(args[1:], []string{"config"}, []string{"apply", "json", "help"})
	}
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	if sub == "status" {
		a, err := app.OpenReadOnly(cfgPath)
		if err != nil {
			return failf("%v", err)
		}
		defer a.Close()
		st, err := a.ScheduleStatus()
		if err != nil {
			return failf("%v", err)
		}
		if am.boolean("json") {
			emitJSON(st)
			return 0
		}
		fmt.Printf("Schedule status\n")
		fmt.Printf("  enabled=%v installed=%v interval=%dmin idle=%dmin strict=%v\n", st.Enabled, st.Installed, st.IntervalMinutes, st.IdleMinutes, st.Strict)
		fmt.Printf("  os=%s backend=%s timer=%s\n", st.OS, st.Backend, st.TimerName)
		for _, f := range st.Files {
			state := "missing"
			if f.Exists {
				state = "present"
			}
			fmt.Printf("  file: %s [%s]\n", f.Path, state)
		}
		for _, w := range st.Warnings {
			fmt.Printf("  warning: %s\n", w)
		}
		return 0
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	if sub == "enable" {
		opts := app.ScheduleOptions{Apply: am.boolean("apply"), Strict: am.boolean("strict")}
		if v := am.get("interval"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return failf("invalid --interval %q: %v", v, err)
			}
			opts.IntervalMinutes = n
		}
		if v := am.get("idle"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return failf("invalid --idle %q: %v", v, err)
			}
			opts.IdleMinutes = n
		}
		res, err := a.EnableSchedule(context.Background(), opts)
		if err != nil {
			return failErr(err)
		}
		return printScheduleResult(res, am.boolean("json"))
	}
	res, err := a.DisableSchedule(context.Background(), app.ScheduleOptions{Apply: am.boolean("apply")})
	if err != nil {
		return failErr(err)
	}
	return printScheduleResult(res, am.boolean("json"))
}

func printScheduleResult(res *app.ScheduleApplyResult, asJSON bool) int {
	if asJSON {
		emitJSON(res)
		return 0
	}
	mode := "dry-run (no changes; pass --apply to install/remove)"
	if res.Applied {
		mode = "applied"
	}
	fmt.Printf("Schedule %s: %s\n", res.Action, mode)
	fmt.Printf("  enabled=%v interval=%dmin idle=%dmin strict=%v\n", res.Enabled, res.IntervalMinutes, res.IdleMinutes, res.Strict)
	fmt.Printf("  config=%s os=%s backend=%s timer=%s\n", res.ConfigPath, res.OS, res.Backend, res.TimerName)
	for _, f := range res.Files {
		fmt.Printf("  file: %s\n", f.Path)
	}
	for _, cmd := range res.Commands {
		line := cmd.Name
		if len(cmd.Args) > 0 {
			line += " " + strings.Join(cmd.Args, " ")
		}
		fmt.Printf("  command: %s\n", line)
	}
	for _, w := range res.Warnings {
		fmt.Printf("  warning: %s\n", w)
	}
	return 0
}

func cmdActivity(args []string) int {
	if len(args) == 0 {
		return failf("usage: s2o activity confirm|allow-idle --session <id> [--reason text]")
	}
	sub := args[0]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printHelp()
		return 0
	}
	if sub != "confirm" && sub != "allow-idle" {
		return failf("unknown activity subcommand %q (want confirm or allow-idle)", sub)
	}
	am, err := nestedFlags(args[1:], []string{"config", "session", "reason", "by"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	key := am.get("session")
	if key == "" && len(am.pos) > 0 {
		key = am.pos[0]
	}
	if key == "" {
		return failf("activity %s requires --session <id>", sub)
	}
	reason := strings.TrimSpace(am.get("reason"))
	by := strings.TrimSpace(am.get("by"))
	if by == "" {
		by = "user"
	}
	if sub == "allow-idle" && reason == "" {
		return failf("activity allow-idle requires --reason text")
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	var res *app.ActivityCommandResult
	if sub == "confirm" {
		if reason == "" {
			reason = "user confirmed closed"
		}
		res, err = a.ConfirmSessionClosed(key, reason, by)
	} else {
		res, err = a.AllowSessionIdle(key, reason, by)
	}
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("Activity updated\n")
	fmt.Printf("  session=%d %s/%s state=%s\n", res.SessionID, res.Agent, res.SourceID, res.State)
	if res.ClosedAt != "" {
		fmt.Printf("  closed_at=%s reason=%s\n", res.ClosedAt, res.Reason)
	}
	if res.Allowed {
		fmt.Printf("  idle_allowed=true reason=%s\n", res.Reason)
	}
	return 0
}

func cmdTransfer(args []string) int {
	am, err := parseArgs(args, []string{"config", "session", "to-device", "to-install", "reason"}, []string{"json", "confirm", "old-device-offline", "offline-ack-old", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	req := app.TransferRequest{
		SessionKey:       am.get("session"),
		ToDeviceID:       am.get("to-device"),
		ToInstallID:      am.get("to-install"),
		Reason:           am.get("reason"),
		OldDeviceOffline: am.boolean("old-device-offline"),
		OfflineAck:       am.boolean("offline-ack-old"),
		Confirm:          am.boolean("confirm"),
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	var pv *app.TransferPreview
	var res *app.TransferResult
	if req.Confirm {
		res, err = a.Transfer(req)
		if res != nil {
			pv = res.Preview
		}
		if res != nil && err != nil && !res.Applied {
			if am.boolean("json") {
				emitJSON(res)
			} else {
				printTransferPreview(pv)
			}
		}
	} else {
		pv, err = a.TransferPreview(req)
	}
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		if res != nil {
			emitJSON(res)
		} else {
			emitJSON(pv)
		}
		return 0
	}
	if res != nil && res.Applied {
		fmt.Printf("Transfer applied\n")
		fmt.Printf("  transfer_id=%d session=%d->? raw_path=%s note_hash=%s\n", res.TransferID, pv.SessionID, pv.RawPath, res.NoteHash)
		fmt.Printf("  owner=%s/%s epoch %d -> %d\n", pv.FromDeviceID, pv.FromInstallID, pv.FromEpoch, pv.ToEpoch)
		fmt.Printf("  next: commit/push the updated note, then the target device pulls, scans and checks ownership epoch.\n")
		return 0
	}
	fmt.Printf("Transfer preview (read-only; nothing written)\n")
	printTransferPreview(pv)
	if pv.Ready {
		fmt.Printf("  ready=true; repeat with --confirm to apply the ownership handoff.\n")
	}
	return 0
}

func printTransferPreview(pv *app.TransferPreview) {
	if pv == nil {
		return
	}
	fmt.Printf("  session=%d %s/%s raw_path=%s\n", pv.SessionID, pv.Agent, pv.SourceID, pv.RawPath)
	fmt.Printf("  owner=%s/%s epoch=%d -> %s/%s epoch=%d\n", pv.FromDeviceID, pv.FromInstallID, pv.FromEpoch, pv.ToDeviceID, pv.ToInstallID, pv.ToEpoch)
	for _, c := range pv.Checks {
		fmt.Printf("  check: %s\n", c)
	}
	for _, w := range pv.Warnings {
		fmt.Printf("  warning: %s\n", w)
	}
	for _, b := range pv.Blockers {
		fmt.Printf("  blocker: %s\n", b)
	}
}

func cmdRebuild(args []string) int {
	am, err := parseArgs(args, []string{"config", "backup"}, []string{"json", "preview", "confirm", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	confirm := am.boolean("confirm") && !am.boolean("preview")
	var a *app.App
	if confirm {
		a, err = app.Open(cfgPath)
	} else {
		a, err = app.OpenReadOnly(cfgPath)
	}
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	pv, err := a.Rebuild(confirm, am.get("backup"))
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(pv)
		return 0
	}
	label := "Rebuild preview (read-only; nothing written)"
	if !pv.Preview {
		label = "Rebuild applied (notes unchanged; backup retained)"
	}
	fmt.Printf("%s\n", label)
	fmt.Printf("  raw_dir=%s scanned=%d valid=%d reconciled=%d\n", pv.RawDir, pv.NotesScanned, pv.ValidNotes, pv.Reconciled)
	fmt.Printf("  sessions existing=%d new=%d changed=%d removed=%d managed_files=%d\n", pv.ExistingSessions, pv.NewSessions, pv.ChangedSessions, pv.RemovedSessions, pv.ManagedFiles)
	if pv.BackupPath != "" {
		fmt.Printf("  backup=%s\n", pv.BackupPath)
	}
	if len(pv.Withheld) > 0 {
		fmt.Printf("  withheld=%d: %s\n", len(pv.Withheld), strings.Join(pv.Withheld, ", "))
	}
	if len(pv.Issues) > 0 {
		fmt.Printf("  issues (%d):\n", len(pv.Issues))
		for _, is := range pv.Issues {
			fmt.Printf("    - %s\n", is)
		}
	}
	if pv.Preview {
		fmt.Printf("Preview only; repeat with --confirm to back up the database and replace derived index rows.\n")
	}
	return 0
}

func cmdFork(args []string) int {
	if len(args) == 0 {
		return failf("usage: s2o fork list|grant|revoke [options]")
	}
	sub := args[0]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printHelp()
		return 0
	}
	if sub != "list" && sub != "grant" && sub != "revoke" {
		return failf("unknown fork subcommand %q (want list, grant or revoke)", sub)
	}
	var am *argMap
	var err error
	switch sub {
	case "list":
		am, err = nestedFlags(args[1:], []string{"config"}, []string{"json", "help"})
	case "grant":
		am, err = nestedFlags(args[1:], []string{"config", "session", "parent", "exclude", "reason"}, []string{"json", "help"})
	case "revoke":
		am, err = nestedFlags(args[1:], []string{"config", "session"}, []string{"json", "help"})
	}
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	if sub == "list" {
		a, err := app.OpenReadOnly(cfgPath)
		if err != nil {
			return failf("%v", err)
		}
		defer a.Close()
		list, err := a.ListForks()
		if err != nil {
			return failErr(err)
		}
		if am.boolean("json") {
			emitJSON(list)
			return 0
		}
		if len(list) == 0 {
			fmt.Printf("No fork sources found.\n")
			return 0
		}
		fmt.Printf("Fork sources (%d)\n", len(list))
		for _, e := range list {
			fmt.Printf("  - %s/%s parent=%s granted=%v exclude=%d prefix_matches=%v parent_ready=%v", e.Agent, e.SourceID, e.ParentSession, e.Granted, e.ExcludedCount, e.PrefixMatches, e.ParentReady)
			if e.Issue != "" {
				fmt.Printf(" issue=%s", e.Issue)
			}
			fmt.Println()
		}
		return 0
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	if sub == "grant" {
		exclude := 0
		if v := strings.TrimSpace(am.get("exclude")); v != "" {
			exclude, err = strconv.Atoi(v)
			if err != nil || exclude < 0 {
				return failf("--exclude must be a non-negative integer")
			}
		}
		res, err := a.GrantFork(am.get("session"), am.get("parent"), exclude, am.get("reason"))
		if err != nil {
			return failErr(err)
		}
		if am.boolean("json") {
			emitJSON(res)
			return 0
		}
		fmt.Printf("Fork grant saved\n")
		fmt.Printf("  session=%s/%s parent=%s excluded=%d kept=%d total=%d\n", res.Grant.Agent, res.Grant.SourceID, res.Grant.ParentSession, res.Grant.ExcludedCount, res.KeptMessages, res.TotalMessages)
		fmt.Printf("  parent_note=%s prefix_digest=%s\n", res.ParentNote, res.Grant.PrefixDigest)
		return 0
	}
	agent, sourceID, err := a.RevokeFork(am.get("session"))
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(map[string]any{"revoked": true, "agent": agent, "source_id": sourceID})
		return 0
	}
	fmt.Printf("Fork grant revoked: %s/%s\n", agent, sourceID)
	return 0
}

func cmdRules(args []string) int {
	if len(args) == 0 {
		return failf("usage: s2o rules check [--config <path>] [--json]")
	}
	sub := args[0]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printHelp()
		return 0
	}
	if sub != "check" {
		return failf("unknown rules subcommand %q (want check)", sub)
	}
	am, err := nestedFlags(args[1:], []string{"config"}, []string{"json", "help"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.OpenReadOnly(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	rep, err := a.CheckRules()
	if err != nil {
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(rep)
		return 0
	}
	fmt.Printf("Redaction rules check (read-only; no source/note/model writes)\n")
	fmt.Printf("  version=%s hash=%s rule_ids=%s\n", rep.CurrentVersion, rep.CurrentHash, strings.Join(rep.RuleIDs, ","))
	fmt.Printf("  scanned=%d changed=%d hits=%d retained=%d\n", rep.Scanned, rep.Changed, rep.Hits, rep.Retained)
	for _, it := range rep.Items {
		fmt.Printf("  - %s/%s raw_path=%s old_version=%s rules_changed=%v hit=%v changed_messages=%d\n", it.Agent, it.SourceID, it.RawPath, it.OldVersion, it.RulesChanged, it.Hit, it.ChangedMsgs)
	}
	for _, iss := range rep.Issues {
		fmt.Printf("  issue: %s\n", iss)
	}
	if rep.Hits > 0 {
		fmt.Printf("Review and rotate exposed credentials before publishing; affected existing notes are retained and updates blocked until reviewed.\n")
	}
	return 0
}

var _ = errors.New
var _ = flag.ErrHelp

func cmdEnhance(args []string) int {
	if len(args) == 0 {
		return failf("usage: s2o enhance run|list|approve|reject --session <id> [options]")
	}
	sub := args[0]
	if sub == "help" || sub == "--help" || sub == "-h" {
		printHelp()
		return 0
	}
	switch sub {
	case "run":
		am, err := nestedFlags(args[1:], []string{"config", "session"}, []string{"json", "help"})
		if err != nil {
			return failf("%v", err)
		}
		if am.boolean("help") {
			printHelp()
			return 0
		}
		cfgPath, err := app.ConfigPath(am.get("config"))
		if err != nil {
			return failf("%v", err)
		}
		a, err := app.Open(cfgPath)
		if err != nil {
			return failf("%v", err)
		}
		defer a.Close()
		sess, err := a.Store.ResolveSession(am.get("session"))
		if err != nil {
			return failErr(err)
		}
		res, err := a.EnhanceSession(context.Background(), sess.Agent, sess.SourceID)
		if err != nil {
			return failErr(err)
		}
		if am.boolean("json") {
			emitJSON(res)
			return 0
		}
		fmt.Printf("Enhancement complete: %s/%s\n", res.Agent, res.SourceID)
		fmt.Printf("  request_key=%s cache_hit=%v model_call=%v auto_approved=%d suggestions=%d rejected=%d\n", res.RequestKey, res.CacheHit, res.ModelCall, res.AutoApproved, len(res.Suggestions), len(res.Rejected))
		for _, s := range res.Suggestions {
			if s.RelationID != "" {
				fmt.Printf("  - relation %s %s -> %s target=%s status=%s confidence=%.2f evidence=%s\n", s.RelationID, s.ConceptID, s.Target, s.Target, s.Status, s.Confidence, strings.Join(s.Evidence, ","))
			} else {
				fmt.Printf("  - concept %s status=%s confidence=%.2f evidence=%s\n", s.ConceptID, s.Status, s.Confidence, strings.Join(s.Evidence, ","))
			}
		}
		for _, r := range res.Rejected {
			fmt.Printf("  - rejected concept=%s relation=%s reason=%s\n", r.ConceptID, r.RelationID, r.Reason)
		}
		return 0
	case "list":
		am, err := nestedFlags(args[1:], []string{"config", "session"}, []string{"json", "help"})
		if err != nil {
			return failf("%v", err)
		}
		if am.boolean("help") {
			printHelp()
			return 0
		}
		cfgPath, err := app.ConfigPath(am.get("config"))
		if err != nil {
			return failf("%v", err)
		}
		a, err := app.OpenReadOnly(cfgPath)
		if err != nil {
			return failf("%v", err)
		}
		defer a.Close()
		sess, err := a.Store.ResolveSession(am.get("session"))
		if err != nil {
			return failErr(err)
		}
		items, err := a.Store.ListModelSuggestions(sess.Agent, sess.SourceID)
		if err != nil {
			return failErr(err)
		}
		if am.boolean("json") {
			emitJSON(items)
			return 0
		}
		fmt.Printf("Model suggestions for %s/%s (%d)\n", sess.Agent, sess.SourceID, len(items))
		for _, s := range items {
			fmt.Printf("  - concept=%s relation=%s target=%s status=%s confidence=%.2f evidence=%s reason=%s\n", s.ConceptID, s.RelationID, s.Target, s.Status, s.Confidence, strings.Join(s.Evidence, ","), s.Reason)
		}
		return 0
	case "approve", "reject":
		am, err := nestedFlags(args[1:], []string{"config", "session", "concept", "relation", "reason"}, []string{"json", "help"})
		if err != nil {
			return failf("%v", err)
		}
		if am.boolean("help") {
			printHelp()
			return 0
		}
		cfgPath, err := app.ConfigPath(am.get("config"))
		if err != nil {
			return failf("%v", err)
		}
		a, err := app.Open(cfgPath)
		if err != nil {
			return failf("%v", err)
		}
		defer a.Close()
		sess, err := a.Store.ResolveSession(am.get("session"))
		if err != nil {
			return failErr(err)
		}
		concept := strings.TrimSpace(am.get("concept"))
		relation := strings.TrimSpace(am.get("relation"))
		status := "approved"
		if sub == "reject" {
			status = "rejected"
		}
		if err := a.DecideEnhancement(sess.Agent, sess.SourceID, concept, relation, status, am.get("reason")); err != nil {
			return failErr(err)
		}
		if am.boolean("json") {
			emitJSON(map[string]any{"agent": sess.Agent, "source_id": sess.SourceID, "concept_id": concept, "relation_id": relation, "status": status})
			return 0
		}
		fmt.Printf("Suggestion %s: %s/%s concept=%s relation=%s\n", status, sess.Agent, sess.SourceID, concept, relation)
		return 0
	default:
		return failf("unknown enhance subcommand %q (want run, list, approve, reject)", sub)
	}
}

func cmdBackfill(args []string) int {
	am, err := parseArgs(args, []string{"config", "scope"}, []string{"json", "help", "preview", "confirm", "model"})
	if err != nil {
		return failf("%v", err)
	}
	if am.boolean("help") {
		printHelp()
		return 0
	}
	cfgPath, err := app.ConfigPath(am.get("config"))
	if err != nil {
		return failf("%v", err)
	}
	a, err := app.Open(cfgPath)
	if err != nil {
		return failf("%v", err)
	}
	defer a.Close()
	preview := am.boolean("preview")
	confirm := am.boolean("confirm")
	if preview && confirm {
		return failf("--preview and --confirm are mutually exclusive")
	}
	if !preview && !confirm {
		preview = true
	}
	res, err := a.Backfill(context.Background(), app.BackfillOptions{
		Preview: preview, Confirm: confirm, Scope: am.get("scope"), Model: am.boolean("model"),
	})
	if err != nil {
		if res != nil && am.boolean("json") {
			emitJSON(res)
		}
		return failErr(err)
	}
	if am.boolean("json") {
		emitJSON(res)
		return 0
	}
	fmt.Printf("Backfill %s\n", res.Status)
	fmt.Printf("  run=%d vocab_version=%d vocab_hash=%s scope=%s\n", res.RunID, res.VocabVersion, res.VocabHash, res.Scope)
	fmt.Printf("  processed=%d changed=%d model_calls=%d model_errors=%d\n", res.Processed, res.Changed, res.ModelCalls, res.ModelErrors)
	for _, id := range res.ChangedIDs {
		fmt.Printf("  - session %d changed\n", id)
	}
	return 0
}
