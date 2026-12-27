package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/flyhigao/session2obesidian/internal/config"
)

type recordingRunner struct {
	calls     [][]string
	failAt    int
	failedRun bool
}

func (r *recordingRunner) Run(ctx context.Context, name string, args ...string) error {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	if r.failAt > 0 && !r.failedRun && len(r.calls) == r.failAt {
		r.failedRun = true
		return errors.New("simulated scheduler failure")
	}
	return nil
}

func TestScheduleDryRunAndStatus(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()
	t.Setenv("HOME", t.TempDir())

	st, err := a.ScheduleStatus()
	if err != nil {
		t.Fatalf("ScheduleStatus: %v", err)
	}
	if st.Enabled || st.Installed || st.IntervalMinutes != 5 || st.IdleMinutes != 30 || st.Strict {
		t.Fatalf("initial status=%+v", st)
	}
	if len(st.Warnings) != 0 {
		t.Fatalf("initial warnings=%v", st.Warnings)
	}
	if len(st.Files) == 0 {
		t.Fatal("expected platform schedule file entries")
	}
	for _, f := range st.Files {
		if f.Exists {
			t.Fatalf("scheduler file should not exist initially: %s", f.Path)
		}
	}

	// enabled=true without installed files is reported as a warning.
	enabledCfg := *a.Cfg
	enabledCfg.Schedule.Enabled = true
	a.Cfg.Schedule.Enabled = true
	st, err = a.ScheduleStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Warnings) == 0 || !strings.Contains(st.Warnings[0], "not installed") {
		t.Fatalf("missing not-installed warning: %+v", st)
	}
	a.Cfg.Schedule.Enabled = false

	ctx := context.Background()
	res, err := a.EnableSchedule(ctx, ScheduleOptions{IntervalMinutes: 7, IdleMinutes: 40, Strict: true})
	if err != nil {
		t.Fatalf("EnableSchedule dry-run: %v", err)
	}
	if !res.DryRun || res.Applied || !res.Enabled || res.IntervalMinutes != 7 || res.IdleMinutes != 40 || !res.Strict {
		t.Fatalf("dry-run result=%+v", res)
	}
	if len(res.Files) == 0 || len(res.Commands) == 0 {
		t.Fatalf("dry-run missing files/commands: %+v", res)
	}
	for _, f := range res.Files {
		if _, err := os.Stat(f.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry-run wrote scheduler file %s: err=%v", f.Path, err)
		}
	}
	cfg, err := config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schedule.Enabled || cfg.Schedule.IntervalMinutes != 5 || cfg.Schedule.IdleMinutes != 30 || cfg.Activity.Strict {
		t.Fatalf("dry-run changed config: schedule=%+v activity=%+v", cfg.Schedule, cfg.Activity)
	}
	st, err = a.ScheduleStatus()
	if err != nil || st.Enabled || st.Installed {
		t.Fatalf("status after dry-run=%+v err=%v", st, err)
	}

	dis, err := a.DisableSchedule(ctx, ScheduleOptions{})
	if err != nil {
		t.Fatalf("DisableSchedule dry-run: %v", err)
	}
	if !dis.DryRun || dis.Applied || dis.Enabled {
		t.Fatalf("disable dry-run=%+v", dis)
	}
}

func TestScheduleEnableApplyAndDisable(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	runner := &recordingRunner{}
	ctx := context.Background()

	res, err := a.EnableSchedule(ctx, ScheduleOptions{
		Apply:           true,
		IntervalMinutes: 7,
		IdleMinutes:     40,
		Strict:          true,
		Runner:          runner,
	})
	if err != nil {
		t.Fatalf("EnableSchedule apply: %v", err)
	}
	if res.DryRun || !res.Applied || !res.Enabled || res.IntervalMinutes != 7 || res.IdleMinutes != 40 || !res.Strict {
		t.Fatalf("apply result=%+v", res)
	}
	if len(runner.calls) == 0 {
		t.Fatal("scheduler backend was not invoked")
	}
	cfg, err := config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Schedule.Enabled || cfg.Schedule.IntervalMinutes != 7 || cfg.Schedule.IdleMinutes != 40 || !cfg.Activity.Strict {
		t.Fatalf("saved config schedule=%+v activity=%+v", cfg.Schedule, cfg.Activity)
	}
	for _, f := range res.Files {
		info, err := os.Stat(f.Path)
		if err != nil {
			t.Fatalf("scheduler file missing %s: %v", f.Path, err)
		}
		if info.Size() == 0 {
			t.Fatalf("scheduler file empty: %s", f.Path)
		}
	}
	st, err := a.ScheduleStatus()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || !st.Installed || st.IntervalMinutes != 7 || st.IdleMinutes != 40 || !st.Strict {
		t.Fatalf("status after enable=%+v", st)
	}
	if len(st.Warnings) != 0 {
		t.Fatalf("warnings after enable=%v", st.Warnings)
	}

	// Dry-run disable must not remove the installed schedule.
	disDry, err := a.DisableSchedule(ctx, ScheduleOptions{Runner: runner})
	if err != nil {
		t.Fatalf("DisableSchedule dry-run: %v", err)
	}
	if !disDry.DryRun || disDry.Applied {
		t.Fatalf("disable dry-run=%+v", disDry)
	}
	for _, f := range res.Files {
		if _, err := os.Stat(f.Path); err != nil {
			t.Fatalf("dry-run disable removed file %s: %v", f.Path, err)
		}
	}

	dis, err := a.DisableSchedule(ctx, ScheduleOptions{Apply: true, Runner: runner})
	if err != nil {
		t.Fatalf("DisableSchedule apply: %v", err)
	}
	if dis.DryRun || !dis.Applied || dis.Enabled {
		t.Fatalf("disable apply result=%+v", dis)
	}
	cfg, err = config.Load(e.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Schedule.Enabled {
		t.Fatalf("schedule.enabled still true after disable: %+v", cfg.Schedule)
	}
	for _, f := range res.Files {
		if _, err := os.Stat(f.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("scheduler file still exists after disable: %s err=%v", f.Path, err)
		}
	}
	st, err = a.ScheduleStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.Installed {
		t.Fatalf("status after disable=%+v", st)
	}
	if len(st.Warnings) != 0 {
		t.Fatalf("warnings after disable=%v", st.Warnings)
	}
}

func TestScheduleEnableRollbackOnBackendFailure(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()
	t.Setenv("HOME", t.TempDir())
	runner := &recordingRunner{failAt: 2}
	ctx := context.Background()

	res, err := a.EnableSchedule(ctx, ScheduleOptions{
		Apply:           true,
		IntervalMinutes: 9,
		IdleMinutes:     45,
		Strict:          true,
		Runner:          runner,
	})
	if err == nil {
		t.Fatal("expected scheduler failure")
	}
	if res == nil || res.Applied {
		t.Fatalf("result after failure=%+v", res)
	}
	cfg, lerr := config.Load(e.configPath)
	if lerr != nil {
		t.Fatal(lerr)
	}
	if cfg.Schedule.Enabled || cfg.Schedule.IntervalMinutes != 5 || cfg.Schedule.IdleMinutes != 30 || cfg.Activity.Strict {
		t.Fatalf("config not restored: schedule=%+v activity=%+v", cfg.Schedule, cfg.Activity)
	}
	if a.Cfg.Schedule.Enabled || a.Cfg.Schedule.IntervalMinutes != 5 || a.Cfg.Schedule.IdleMinutes != 30 || a.Cfg.Activity.Strict {
		t.Fatalf("in-memory config not restored: schedule=%+v activity=%+v", a.Cfg.Schedule, a.Cfg.Activity)
	}
	if len(res.Files) == 0 {
		t.Fatal("result should include planned files")
	}
	for _, f := range res.Files {
		if _, serr := os.Stat(f.Path); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("scheduler file left after failed enable: %s err=%v", f.Path, serr)
		}
	}
	st, serr := a.ScheduleStatus()
	if serr != nil {
		t.Fatal(serr)
	}
	if st.Enabled || st.Installed {
		t.Fatalf("status after failed enable=%+v", st)
	}
}

func TestScheduleRejectsInvalidOptionsBeforeWriting(t *testing.T) {
	e := setupRegressionEnv(t)
	a := e.initApp(t)
	defer a.Close()
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		opts ScheduleOptions
		want string
	}{
		{"invalid interval", ScheduleOptions{IntervalMinutes: -1}, "interval_minutes"},
		{"invalid interval high", ScheduleOptions{IntervalMinutes: 1441}, "interval_minutes"},
		{"invalid idle", ScheduleOptions{IdleMinutes: -1}, "idle_minutes"},
		{"invalid idle high", ScheduleOptions{IdleMinutes: 43201}, "idle_minutes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := a.EnableSchedule(ctx, tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v want substring %q", err, tc.want)
			}
		})
	}
}
