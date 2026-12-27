package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateScheduleActivityDefaults(t *testing.T) {
	c := baseConfig(t)
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if c.Schedule.Enabled {
		t.Fatal("schedule should default to disabled")
	}
	if c.Schedule.IntervalMinutes != 5 || c.Schedule.IdleMinutes != 30 {
		t.Fatalf("schedule defaults=%+v want interval=5 idle=30", c.Schedule)
	}
	if c.Activity.StartupGraceSeconds != 120 || c.Activity.PollSeconds != 60 || c.Activity.Strict {
		t.Fatalf("activity defaults=%+v want grace=120 poll=60 strict=false", c.Activity)
	}
}

func TestSaveAndLoadScheduleActivity(t *testing.T) {
	dir := t.TempDir()
	c := baseConfig(t)
	c.Path = filepath.Join(dir, "config.yaml")
	c.Schedule = ScheduleConfig{Enabled: true, IntervalMinutes: 7, IdleMinutes: 45}
	c.Activity = ActivityConfig{StartupGraceSeconds: 30, PollSeconds: 15, Strict: true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(c.Path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Schedule != (ScheduleConfig{Enabled: true, IntervalMinutes: 7, IdleMinutes: 45}) {
		t.Fatalf("schedule=%+v", loaded.Schedule)
	}
	if loaded.Activity != (ActivityConfig{StartupGraceSeconds: 30, PollSeconds: 15, Strict: true}) {
		t.Fatalf("activity=%+v", loaded.Activity)
	}
}

func TestValidateRejectsInvalidScheduleActivity(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"interval negative", func(c *Config) { c.Schedule.IntervalMinutes = -1 }, "schedule.interval_minutes"},
		{"interval too large", func(c *Config) { c.Schedule.IntervalMinutes = 1441 }, "schedule.interval_minutes"},
		{"idle negative", func(c *Config) { c.Schedule.IdleMinutes = -1 }, "schedule.idle_minutes"},
		{"idle too large", func(c *Config) { c.Schedule.IdleMinutes = 43201 }, "schedule.idle_minutes"},
		{"grace negative", func(c *Config) { c.Activity.StartupGraceSeconds = -1 }, "activity.startup_grace_seconds"},
		{"poll negative", func(c *Config) { c.Activity.PollSeconds = -1 }, "activity.poll_seconds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseConfig(t)
			tc.mod(c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate error=%v, want substring %q", err, tc.want)
			}
		})
	}
}
