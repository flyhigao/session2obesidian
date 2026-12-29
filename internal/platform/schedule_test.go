package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func baseSpec(t *testing.T) ScheduleSpec {
	t.Helper()
	home := t.TempDir()
	return ScheduleSpec{
		Executable:      "/opt/s2o/bin/s2o",
		ConfigPath:      filepath.Join(home, ".config", "s2o", "config.yaml"),
		IntervalMinutes: 5,
		HomeDir:         home,
		ConfigHome:      filepath.Join(home, ".config"),
		User:            `DOMAIN\alice`,
		UID:             501,
		Now:             time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestBuildSchedulePlanLinux(t *testing.T) {
	spec := baseSpec(t)
	plan, err := BuildSchedulePlan("linux", spec)
	if err != nil {
		t.Fatalf("BuildSchedulePlan: %v", err)
	}
	if plan.Name != LinuxTimerName || len(plan.Files) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	service := plan.Files[0]
	timer := plan.Files[1]
	if service.Path != filepath.Join(spec.ConfigHome, "systemd", "user", LinuxServiceName) {
		t.Fatalf("service path=%s", service.Path)
	}
	if !strings.Contains(string(service.Content), "ExecStart=/opt/s2o/bin/s2o scan --scheduled --config "+spec.ConfigPath) {
		t.Fatalf("service content unexpected:\n%s", service.Content)
	}
	if !strings.Contains(string(timer.Content), "OnActiveSec=20s") || !strings.Contains(string(timer.Content), "OnUnitActiveSec=5min") {
		t.Fatalf("timer content unexpected:\n%s", timer.Content)
	}
	if len(plan.Enable) != 2 || plan.Enable[1].Name != "systemctl" || strings.Join(plan.Enable[1].Args, " ") != "--user enable --now s2o.timer" {
		t.Fatalf("enable commands unexpected: %+v", plan.Enable)
	}
	if len(plan.Disable) != 2 || strings.Join(plan.Disable[0].Args, " ") != "--user disable --now s2o.timer" {
		t.Fatalf("disable commands unexpected: %+v", plan.Disable)
	}
}

func TestBuildSchedulePlanLinuxQuotesExecutableAndConfig(t *testing.T) {
	spec := baseSpec(t)
	spec.Executable = "/opt/My App/bin/s2o"
	spec.ConfigPath = "/home/user/my config/100% done.yaml"
	plan, err := BuildSchedulePlan("linux", spec)
	if err != nil {
		t.Fatalf("BuildSchedulePlan: %v", err)
	}
	service := string(plan.Files[0].Content)
	want := `ExecStart="/opt/My App/bin/s2o" scan --scheduled --config "/home/user/my config/100%% done.yaml"`
	if !strings.Contains(service, want) {
		t.Fatalf("service missing %q:\n%s", want, service)
	}
}

func TestBuildSchedulePlanDarwin(t *testing.T) {
	spec := baseSpec(t)
	plan, err := BuildSchedulePlan("darwin", spec)
	if err != nil {
		t.Fatalf("BuildSchedulePlan: %v", err)
	}
	if plan.Name != DarwinLabel || len(plan.Files) != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if want := filepath.Join(spec.HomeDir, "Library", "LaunchAgents", DarwinLabel+".plist"); plan.Files[0].Path != want {
		t.Fatalf("plist path=%s want %s", plan.Files[0].Path, want)
	}
	body := string(plan.Files[0].Content)
	for _, want := range []string{
		"<string>" + DarwinLabel + "</string>",
		"<string>" + spec.Executable + "</string>",
		"<string>scan</string>",
		"<string>--scheduled</string>",
		"<key>StartInterval</key>",
		"<integer>300</integer>",
		"<key>RunAtLoad</key>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("plist missing %q:\n%s", want, body)
		}
	}
	if len(plan.Enable) != 2 || plan.Enable[1].Name != "launchctl" || strings.Join(plan.Enable[1].Args, " ") != "bootstrap gui/501 "+plan.Files[0].Path {
		t.Fatalf("enable commands unexpected: %+v", plan.Enable)
	}
	// XML-sensitive paths must be escaped.
	spec.Executable = "/Applications/A & B/s2o"
	plan, err = BuildSchedulePlan("darwin", spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plan.Files[0].Content), "/Applications/A &amp; B/s2o") {
		t.Fatalf("plist missing escaped executable:\n%s", plan.Files[0].Content)
	}
}

func decodeUTF16LEWithBOM(t *testing.T, b []byte) string {
	t.Helper()
	if len(b) < 2 || b[0] != 0xff || b[1] != 0xfe {
		t.Fatalf("missing UTF-16LE BOM: % x", b[:min(4, len(b))])
	}
	u := make([]uint16, 0, (len(b)-2)/2)
	for i := 2; i+1 < len(b); i += 2 {
		u = append(u, binary.LittleEndian.Uint16(b[i:]))
	}
	return string(utf16.Decode(u))
}

func TestBuildSchedulePlanWindows(t *testing.T) {
	spec := baseSpec(t)
	spec.ConfigPath = filepath.Join(t.TempDir(), "s2o config.yaml")
	spec.User = `DOMAIN\Alice & Bob`
	spec.Executable = `C:\Tools\S2O & Co\s2o.exe`
	plan, err := BuildSchedulePlan("windows", spec)
	if err != nil {
		t.Fatalf("BuildSchedulePlan: %v", err)
	}
	if plan.Name != WindowsTaskName || len(plan.Files) != 1 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if filepath.Dir(plan.Files[0].Path) != filepath.Dir(spec.ConfigPath) {
		t.Fatalf("task xml path=%s", plan.Files[0].Path)
	}
	body := decodeUTF16LEWithBOM(t, plan.Files[0].Content)
	for _, want := range []string{
		"DOMAIN\\Alice &amp; Bob",
		"C:\\Tools\\S2O &amp; Co\\s2o.exe",
		"<Interval>PT5M</Interval>",
		"<StartBoundary>2026-01-02T03:04:05Z</StartBoundary>",
		"scan --scheduled --config",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("task xml missing %q:\n%s", want, body)
		}
	}
	if len(plan.Enable) != 2 || plan.Enable[0].Name != "schtasks" {
		t.Fatalf("enable commands unexpected: %+v", plan.Enable)
	}
	if got := strings.Join(plan.Enable[0].Args, " "); !strings.Contains(got, "/Create /TN "+WindowsTaskName+" /XML ") {
		t.Fatalf("create args=%q", got)
	}
}

func TestBuildSchedulePlanValidation(t *testing.T) {
	if _, err := BuildSchedulePlan("plan9", baseSpec(t)); err == nil || !strings.Contains(err.Error(), "unsupported OS") {
		t.Fatalf("unsupported OS error=%v", err)
	}
	spec := baseSpec(t)
	if _, err := BuildSchedulePlan("linux", spec); err != nil {
		t.Fatalf("baseline spec: %v", err)
	}
	for _, tc := range []struct {
		name string
		mod  func(*ScheduleSpec)
		want string
	}{
		{"empty executable", func(s *ScheduleSpec) { s.Executable = "" }, "executable"},
		{"empty config", func(s *ScheduleSpec) { s.ConfigPath = "" }, "config path"},
		{"zero interval becomes default", func(s *ScheduleSpec) { s.IntervalMinutes = 0 }, ""},
		{"negative interval", func(s *ScheduleSpec) { s.IntervalMinutes = -1 }, "between 1 and 1440"},
		{"too large interval", func(s *ScheduleSpec) { s.IntervalMinutes = 1441 }, "between 1 and 1440"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := baseSpec(t)
			tc.mod(&s)
			plan, err := BuildSchedulePlan("linux", s)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !strings.Contains(string(plan.Files[1].Content), "OnUnitActiveSec=5min") {
					t.Fatalf("default interval not applied:\n%s", plan.Files[1].Content)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v, want substring %q", err, tc.want)
			}
		})
	}
}

type fakeRunner struct {
	calls  []string
	failOn string
	failed bool
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) error {
	line := strings.TrimSpace(name + " " + strings.Join(args, " "))
	f.calls = append(f.calls, line)
	if f.failOn != "" && !f.failed && strings.Contains(line, f.failOn) {
		f.failed = true
		return errors.New("simulated failure")
	}
	return nil
}

func TestEnableDisableScheduleFilesAndCommands(t *testing.T) {
	spec := baseSpec(t)
	runner := &fakeRunner{}
	plan, err := EnableSchedule(context.Background(), "linux", spec, runner)
	if err != nil {
		t.Fatalf("EnableSchedule: %v", err)
	}
	for _, f := range plan.Files {
		st, err := os.Stat(f.Path)
		if err != nil {
			t.Fatalf("scheduled file missing %s: %v", f.Path, err)
		}
		if st.Mode().Perm() != 0o644 {
			t.Fatalf("%s mode=%o want 644", f.Path, st.Mode().Perm())
		}
	}
	if len(runner.calls) != 2 {
		t.Fatalf("enable calls=%v", runner.calls)
	}
	_, states, err := InspectSchedule("linux", spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range states {
		if !st.Exists {
			t.Fatalf("expected installed file %s", st.Path)
		}
	}
	runner.calls = nil
	if _, err := DisableSchedule(context.Background(), "linux", spec, runner); err != nil {
		t.Fatalf("DisableSchedule: %v", err)
	}
	for _, f := range plan.Files {
		if _, err := os.Stat(f.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("file should be removed %s: err=%v", f.Path, err)
		}
	}
	if len(runner.calls) != 2 {
		t.Fatalf("disable calls=%v", runner.calls)
	}
	_, states, err = InspectSchedule("linux", spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range states {
		if st.Exists {
			t.Fatalf("expected removed file %s", st.Path)
		}
	}
}

func TestEnableScheduleReportsBackendFailure(t *testing.T) {
	spec := baseSpec(t)
	runner := &fakeRunner{failOn: "enable --now"}
	if _, err := EnableSchedule(context.Background(), "linux", spec, runner); err == nil {
		t.Fatal("expected backend failure")
	}
	plan, _ := BuildSchedulePlan("linux", spec)
	for _, f := range plan.Files {
		if _, err := os.Stat(f.Path); !errors.Is(err, os.ErrNotExist) {
			// EnableSchedule writes files before running commands; it must not
			// silently leave them behind when a backend command errors.
			t.Fatalf("failed enable left schedule file %s (err=%v)", f.Path, err)
		}
	}
}

func TestBuildSchedulePlanCustomTaskArgs(t *testing.T) {
	linuxSpec := baseSpec(t)
	linuxSpec.TaskArgs = []string{"run"}
	linuxPlan, err := BuildSchedulePlan("linux", linuxSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(linuxPlan.Files[0].Content), "ExecStart=/opt/s2o/bin/s2o run --config "+linuxSpec.ConfigPath) {
		t.Fatalf("linux custom args missing:\n%s", linuxPlan.Files[0].Content)
	}
	darwinSpec := baseSpec(t)
	darwinSpec.TaskArgs = []string{"run"}
	darwinPlan, err := BuildSchedulePlan("darwin", darwinSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(darwinPlan.Files[0].Content), "<string>run</string>") {
		t.Fatalf("darwin custom args missing:\n%s", darwinPlan.Files[0].Content)
	}
	winSpec := baseSpec(t)
	winSpec.TaskArgs = []string{"run"}
	winPlan, err := BuildSchedulePlan("windows", winSpec)
	if err != nil {
		t.Fatal(err)
	}
	if body := decodeUTF16LEWithBOM(t, winPlan.Files[0].Content); !strings.Contains(body, "run --config") {
		t.Fatalf("windows custom args missing:\n%s", body)
	}
}
