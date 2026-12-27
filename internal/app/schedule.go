package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/platform"
)

// ScheduleStatus reports the configured scheduling mode and whether generated
// scheduler files are present for the current OS.
type ScheduleStatus struct {
	Enabled         bool                         `json:"enabled"`
	Installed       bool                         `json:"installed"`
	IntervalMinutes int                          `json:"interval_minutes"`
	IdleMinutes     int                          `json:"idle_minutes"`
	Strict          bool                         `json:"strict"`
	OS              string                       `json:"os"`
	Backend         string                       `json:"backend"`
	TimerName       string                       `json:"timer_name,omitempty"`
	Files           []platform.ScheduleFileState `json:"files,omitempty"`
	Warnings        []string                     `json:"warnings,omitempty"`
}

// ScheduleOptions controls schedule enable/disable. DryRun is the default for
// the CLI; callers must explicitly request Apply to write anything.
type ScheduleOptions struct {
	Apply           bool
	IntervalMinutes int
	IdleMinutes     int
	Strict          bool
	Runner          platform.Runner
}

// ScheduleApplyResult describes the plan and what an enable/disable operation
// did (or would do in dry-run mode).
type ScheduleApplyResult struct {
	Action          string                     `json:"action"`
	Applied         bool                       `json:"applied"`
	DryRun          bool                       `json:"dry_run"`
	ConfigPath      string                     `json:"config_path"`
	OS              string                     `json:"os"`
	Backend         string                     `json:"backend"`
	TimerName       string                     `json:"timer_name,omitempty"`
	Enabled         bool                       `json:"enabled"`
	IntervalMinutes int                        `json:"interval_minutes"`
	IdleMinutes     int                        `json:"idle_minutes"`
	Strict          bool                       `json:"strict"`
	Files           []platform.ScheduleFile    `json:"files,omitempty"`
	Commands        []platform.ScheduleCommand `json:"commands,omitempty"`
	Warnings        []string                   `json:"warnings,omitempty"`
}

func (a *App) scheduleSpec() (platform.ScheduleSpec, error) {
	exe, err := os.Executable()
	if err != nil {
		return platform.ScheduleSpec{}, fmt.Errorf("resolve s2o executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return platform.ScheduleSpec{
		Executable:      exe,
		ConfigPath:      a.Cfg.Path,
		IntervalMinutes: a.Cfg.Schedule.IntervalMinutes,
	}, nil
}

// ScheduleStatus returns a read-only view of schedule configuration and
// generated scheduler files.
func (a *App) ScheduleStatus() (*ScheduleStatus, error) {
	spec, err := a.scheduleSpec()
	if err != nil {
		return nil, err
	}
	plan, states, err := platform.InspectSchedule(runtime.GOOS, spec)
	if err != nil {
		return nil, err
	}
	installed := len(states) > 0
	for _, st := range states {
		if !st.Exists {
			installed = false
			break
		}
	}
	out := &ScheduleStatus{
		Enabled:         a.Cfg.Schedule.Enabled,
		Installed:       installed,
		IntervalMinutes: a.Cfg.Schedule.IntervalMinutes,
		IdleMinutes:     a.Cfg.Schedule.IdleMinutes,
		Strict:          a.Cfg.Activity.Strict,
		OS:              runtime.GOOS,
		Backend:         plan.Name,
		TimerName:       plan.Name,
		Files:           states,
	}
	if out.Enabled && !installed {
		out.Warnings = append(out.Warnings, "schedule.enabled is true but generated scheduler files are not installed; run `s2o schedule enable --apply`")
	}
	if !out.Enabled && installed {
		out.Warnings = append(out.Warnings, "scheduler files exist while schedule.enabled is false; run `s2o schedule disable --apply` to clean up")
	}
	return out, nil
}

// EnableSchedule prepares (and with Apply=true installs) the user-level
// scheduler and marks schedule.enabled in config. Without Apply it performs no
// writes and returns the exact files/commands that would be used.
func (a *App) EnableSchedule(ctx context.Context, opts ScheduleOptions) (*ScheduleApplyResult, error) {
	if a.Cfg == nil || strings.TrimSpace(a.Cfg.Path) == "" {
		return nil, errors.New("config path is empty")
	}
	interval := opts.IntervalMinutes
	if interval == 0 {
		interval = a.Cfg.Schedule.IntervalMinutes
	}
	idle := opts.IdleMinutes
	if idle == 0 {
		idle = a.Cfg.Schedule.IdleMinutes
	}
	if interval < 1 || interval > 24*60 {
		return nil, fmt.Errorf("interval_minutes must be between 1 and 1440, got %d", interval)
	}
	if idle < 1 || idle > 30*24*60 {
		return nil, fmt.Errorf("idle_minutes must be between 1 and 43200, got %d", idle)
	}
	spec, err := a.scheduleSpec()
	if err != nil {
		return nil, err
	}
	spec.IntervalMinutes = interval
	plan, err := platform.BuildSchedulePlan(runtime.GOOS, spec)
	if err != nil {
		return nil, err
	}
	result := &ScheduleApplyResult{
		Action:          "enable",
		DryRun:          !opts.Apply,
		ConfigPath:      a.Cfg.Path,
		OS:              runtime.GOOS,
		Backend:         plan.Name,
		TimerName:       plan.Name,
		Enabled:         true,
		IntervalMinutes: interval,
		IdleMinutes:     idle,
		Strict:          a.Cfg.Activity.Strict || opts.Strict,
		Files:           plan.Files,
		Commands:        plan.Enable,
	}
	if !opts.Apply {
		return result, nil
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return result, err
	}
	defer locks.Release()

	oldSchedule := a.Cfg.Schedule
	oldStrict := a.Cfg.Activity.Strict
	a.Cfg.Schedule.Enabled = true
	a.Cfg.Schedule.IntervalMinutes = interval
	a.Cfg.Schedule.IdleMinutes = idle
	if opts.Strict {
		a.Cfg.Activity.Strict = true
	}
	if err := a.Cfg.Save(); err != nil {
		a.Cfg.Schedule = oldSchedule
		a.Cfg.Activity.Strict = oldStrict
		return result, fmt.Errorf("save config: %w", err)
	}
	runner := opts.Runner
	if runner == nil {
		runner = platform.ExecRunner{}
	}
	if _, err := platform.EnableSchedule(ctx, runtime.GOOS, spec, runner); err != nil {
		// Best-effort rollback of scheduler files/units and config state.
		_, _ = platform.DisableSchedule(context.Background(), runtime.GOOS, spec, runner)
		a.Cfg.Schedule = oldSchedule
		a.Cfg.Activity.Strict = oldStrict
		if restoreErr := a.Cfg.Save(); restoreErr != nil {
			return result, fmt.Errorf("install schedule: %w (restore config: %v)", err, restoreErr)
		}
		return result, fmt.Errorf("install schedule: %w", err)
	}
	result.Applied = true
	return result, nil
}

// DisableSchedule stops and removes generated scheduler files and clears the
// config schedule.enabled flag when Apply=true.
func (a *App) DisableSchedule(ctx context.Context, opts ScheduleOptions) (*ScheduleApplyResult, error) {
	if a.Cfg == nil || strings.TrimSpace(a.Cfg.Path) == "" {
		return nil, errors.New("config path is empty")
	}
	spec, err := a.scheduleSpec()
	if err != nil {
		return nil, err
	}
	plan, err := platform.BuildSchedulePlan(runtime.GOOS, spec)
	if err != nil {
		return nil, err
	}
	result := &ScheduleApplyResult{
		Action:          "disable",
		DryRun:          !opts.Apply,
		ConfigPath:      a.Cfg.Path,
		OS:              runtime.GOOS,
		Backend:         plan.Name,
		TimerName:       plan.Name,
		Enabled:         false,
		IntervalMinutes: a.Cfg.Schedule.IntervalMinutes,
		IdleMinutes:     a.Cfg.Schedule.IdleMinutes,
		Strict:          a.Cfg.Activity.Strict,
		Files:           plan.Files,
		Commands:        plan.Disable,
	}
	if !opts.Apply {
		return result, nil
	}
	locks, err := a.acquireTaskLocks()
	if err != nil {
		return result, err
	}
	defer locks.Release()
	runner := opts.Runner
	if runner == nil {
		runner = platform.ExecRunner{}
	}
	if _, err := platform.DisableSchedule(ctx, runtime.GOOS, spec, runner); err != nil {
		return result, fmt.Errorf("remove schedule: %w", err)
	}
	old := a.Cfg.Schedule.Enabled
	a.Cfg.Schedule.Enabled = false
	if err := a.Cfg.Save(); err != nil {
		a.Cfg.Schedule.Enabled = old
		return result, fmt.Errorf("save config: %w", err)
	}
	result.Applied = true
	return result, nil
}
