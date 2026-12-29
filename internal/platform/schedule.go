package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	// DefaultIntervalMinutes is the default scheduled scan interval.
	DefaultIntervalMinutes = 5
	// DefaultIdleMinutes is the default stable observation window before a
	// session is considered idle.
	DefaultIdleMinutes = 30

	LinuxServiceName = "s2o.service"
	LinuxTimerName   = "s2o.timer"
	DarwinLabel      = "com.flyhigao.session2obesidian"
	WindowsTaskName  = `\S2O\Session2Obsidian`
)

// ScheduleFile is a generated scheduler file.
type ScheduleFile struct {
	Path    string
	Content []byte
	Mode    os.FileMode
}

// ScheduleCommand is one command needed to install or remove a schedule.
type ScheduleCommand struct {
	Name        string
	Args        []string
	IgnoreError bool
}

// SchedulePlan describes all files and commands for one OS scheduler backend.
type SchedulePlan struct {
	GOOS    string
	Name    string
	Files   []ScheduleFile
	Enable  []ScheduleCommand
	Disable []ScheduleCommand
}

// ScheduleSpec contains the inputs shared by all OS scheduler backends.
type ScheduleSpec struct {
	Executable string
	ConfigPath string
	// TaskArgs is the subcommand placed before --config. It defaults to
	// ["scan", "--scheduled"] for the standalone s2o binary; the agent uses
	// ["run"].
	TaskArgs        []string
	IntervalMinutes int
	HomeDir         string
	ConfigHome      string
	User            string
	UID             int
	Now             time.Time
}

// Runner executes scheduler control commands. Tests can replace it.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) error
}

// ExecRunner runs commands using os/exec.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

func (s ScheduleSpec) normalized() (ScheduleSpec, error) {
	if strings.TrimSpace(s.Executable) == "" {
		return s, errors.New("schedule: executable path is required")
	}
	if strings.TrimSpace(s.ConfigPath) == "" {
		return s, errors.New("schedule: config path is required")
	}
	exe, err := filepath.Abs(s.Executable)
	if err != nil {
		return s, err
	}
	cfg, err := filepath.Abs(s.ConfigPath)
	if err != nil {
		return s, err
	}
	s.Executable = filepath.Clean(exe)
	s.ConfigPath = filepath.Clean(cfg)
	if len(s.TaskArgs) == 0 {
		s.TaskArgs = []string{"scan", "--scheduled"}
	} else {
		s.TaskArgs = append([]string(nil), s.TaskArgs...)
	}
	if s.IntervalMinutes == 0 {
		s.IntervalMinutes = DefaultIntervalMinutes
	}
	if s.IntervalMinutes < 1 || s.IntervalMinutes > 24*60 {
		return s, fmt.Errorf("schedule: interval_minutes must be between 1 and 1440, got %d", s.IntervalMinutes)
	}
	if strings.TrimSpace(s.HomeDir) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return s, fmt.Errorf("schedule: determine home directory: %w", err)
		}
		s.HomeDir = home
	}
	s.HomeDir = filepath.Clean(s.HomeDir)
	if strings.TrimSpace(s.ConfigHome) == "" {
		s.ConfigHome = filepath.Join(s.HomeDir, ".config")
	}
	s.ConfigHome = filepath.Clean(s.ConfigHome)
	if s.UID <= 0 && runtime.GOOS != "windows" {
		s.UID = os.Getuid()
	}
	if s.Now.IsZero() {
		s.Now = time.Now().UTC()
	} else {
		s.Now = s.Now.UTC()
	}
	return s, nil
}

// BuildSchedulePlan returns the files and commands for the requested OS. It
// performs no writes, so all three backends can be unit tested on any host.
func BuildSchedulePlan(goos string, spec ScheduleSpec) (SchedulePlan, error) {
	s, err := spec.normalized()
	if err != nil {
		return SchedulePlan{}, err
	}
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "linux":
		return buildLinuxPlan(s), nil
	case "darwin", "macos":
		return buildDarwinPlan(s), nil
	case "windows":
		return buildWindowsPlan(s), nil
	default:
		return SchedulePlan{}, fmt.Errorf("schedule: unsupported OS %q", goos)
	}
}

func buildLinuxPlan(s ScheduleSpec) SchedulePlan {
	unitDir := filepath.Join(s.ConfigHome, "systemd", "user")
	execArgs := make([]string, 0, len(s.TaskArgs)+3)
	execArgs = append(execArgs, systemdArg(s.Executable))
	for _, arg := range s.TaskArgs {
		execArgs = append(execArgs, systemdArg(arg))
	}
	execArgs = append(execArgs, "--config", systemdArg(s.ConfigPath))
	service := "[Unit]\n" +
		"Description=Session2Obsidian scheduled scan\n\n" +
		"[Service]\n" +
		"Type=oneshot\n" +
		"ExecStart=" + strings.Join(execArgs, " ") + "\n"
	timer := "[Unit]\n" +
		"Description=Session2Obsidian scheduled scan every " + strconv.Itoa(s.IntervalMinutes) + " minutes\n\n" +
		"[Timer]\n" +
		"OnActiveSec=20s\n" +
		"OnUnitActiveSec=" + strconv.Itoa(s.IntervalMinutes) + "min\n" +
		"AccuracySec=30s\n" +
		"Unit=" + LinuxServiceName + "\n\n" +
		"[Install]\n" +
		"WantedBy=timers.target\n"
	return SchedulePlan{
		GOOS: "linux",
		Name: LinuxTimerName,
		Files: []ScheduleFile{
			{Path: filepath.Join(unitDir, LinuxServiceName), Content: []byte(service), Mode: 0o644},
			{Path: filepath.Join(unitDir, LinuxTimerName), Content: []byte(timer), Mode: 0o644},
		},
		Enable: []ScheduleCommand{
			{Name: "systemctl", Args: []string{"--user", "daemon-reload"}},
			{Name: "systemctl", Args: []string{"--user", "enable", "--now", LinuxTimerName}},
		},
		Disable: []ScheduleCommand{
			{Name: "systemctl", Args: []string{"--user", "disable", "--now", LinuxTimerName}, IgnoreError: true},
			{Name: "systemctl", Args: []string{"--user", "daemon-reload"}, IgnoreError: true},
		},
	}
}

func systemdArg(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " \t\n\"'\\") {
		return `"` + s + `"`
	}
	return s
}

func buildDarwinPlan(s ScheduleSpec) SchedulePlan {
	agentsDir := filepath.Join(s.HomeDir, "Library", "LaunchAgents")
	plistPath := filepath.Join(agentsDir, DarwinLabel+".plist")
	args := append([]string{s.Executable}, s.TaskArgs...)
	args = append(args, "--config", s.ConfigPath)
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	b.WriteString("  <key>Label</key>\n  <string>" + xmlEscape(DarwinLabel) + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, a := range args {
		b.WriteString("    <string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("  <key>StartInterval</key>\n  <integer>" + strconv.Itoa(s.IntervalMinutes*60) + "</integer>\n")
	b.WriteString("  <key>ProcessType</key>\n  <string>Background</string>\n")
	b.WriteString("</dict>\n</plist>\n")
	uid := s.UID
	if uid <= 0 {
		uid = 501
	}
	domain := "gui/" + strconv.Itoa(uid)
	return SchedulePlan{
		GOOS: "darwin",
		Name: DarwinLabel,
		Files: []ScheduleFile{
			{Path: plistPath, Content: []byte(b.String()), Mode: 0o644},
		},
		Enable: []ScheduleCommand{
			{Name: "launchctl", Args: []string{"bootout", domain + "/" + DarwinLabel}, IgnoreError: true},
			{Name: "launchctl", Args: []string{"bootstrap", domain, plistPath}},
		},
		Disable: []ScheduleCommand{
			{Name: "launchctl", Args: []string{"bootout", domain + "/" + DarwinLabel}, IgnoreError: true},
		},
	}
}

func buildWindowsPlan(s ScheduleSpec) SchedulePlan {
	taskXMLPath := filepath.Join(filepath.Dir(s.ConfigPath), "s2o-task.xml")
	user := strings.TrimSpace(s.User)
	if user == "" {
		user = strings.TrimSpace(os.Getenv("USERNAME"))
		if user == "" {
			user = "CURRENT_USER"
		}
	}
	start := s.Now.Format("2006-01-02T15:04:05Z")
	interval := fmt.Sprintf("PT%dM", s.IntervalMinutes)
	taskArgs := make([]string, 0, len(s.TaskArgs))
	for _, arg := range s.TaskArgs {
		if strings.ContainsAny(arg, " \t\"'") {
			taskArgs = append(taskArgs, `"`+strings.ReplaceAll(arg, `"`, `\"`)+`"`)
		} else {
			taskArgs = append(taskArgs, arg)
		}
	}
	taskArgsText := strings.Join(taskArgs, " ")
	if taskArgsText != "" {
		taskArgsText += " "
	}
	xmlText := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Session2Obsidian scheduled scan</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>%s</UserId>
      <Delay>PT20S</Delay>
    </LogonTrigger>
    <TimeTrigger>
      <Enabled>true</Enabled>
      <StartBoundary>%s</StartBoundary>
      <Repetition>
        <Interval>%s</Interval>
        <StopAtDurationEnd>false</StopAtDurationEnd>
      </Repetition>
    </TimeTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>%s</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT10M</ExecutionTimeLimit>
    <Priority>7</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>
      <Arguments>%s--config &quot;%s&quot;</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(user), start, interval, xmlEscape(user), xmlEscape(s.Executable), xmlEscape(taskArgsText), xmlEscape(s.ConfigPath))
	taskXML := utf16LEWithBOM(xmlText)
	return SchedulePlan{
		GOOS: "windows",
		Name: WindowsTaskName,
		Files: []ScheduleFile{
			{Path: taskXMLPath, Content: taskXML, Mode: 0o644},
		},
		Enable: []ScheduleCommand{
			{Name: "schtasks", Args: []string{"/Create", "/TN", WindowsTaskName, "/XML", taskXMLPath, "/F"}},
			{Name: "schtasks", Args: []string{"/Run", "/TN", WindowsTaskName}, IgnoreError: true},
		},
		Disable: []ScheduleCommand{
			{Name: "schtasks", Args: []string{"/Delete", "/TN", WindowsTaskName, "/F"}, IgnoreError: true},
		},
	}
}

func xmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&apos;",
	)
	return r.Replace(s)
}

func utf16LEWithBOM(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(u)*2)
	out[0], out[1] = 0xff, 0xfe
	for i, v := range u {
		binary.LittleEndian.PutUint16(out[2+i*2:], v)
	}
	return out
}

// EnableSchedule writes scheduler files and runs backend enable commands.
func EnableSchedule(ctx context.Context, goos string, spec ScheduleSpec, runner Runner) (SchedulePlan, error) {
	plan, err := BuildSchedulePlan(goos, spec)
	if err != nil {
		return plan, err
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	for _, f := range plan.Files {
		if err := writeScheduleFile(f); err != nil {
			return plan, err
		}
	}
	for _, cmd := range plan.Enable {
		if err := runner.Run(ctx, cmd.Name, cmd.Args...); err != nil {
			if cmd.IgnoreError {
				continue
			}
			// Do not leave generated scheduler files behind when the backend
			// failed to activate them; the caller may still run its own
			// best-effort disable/rollback path.
			for _, f := range plan.Files {
				_ = os.Remove(f.Path)
			}
			return plan, err
		}
	}
	return plan, nil
}

// DisableSchedule stops the background schedule and removes generated files.
// Backend stop commands are best-effort so a partially installed schedule can
// still be cleaned up; file removal failures are returned.
func DisableSchedule(ctx context.Context, goos string, spec ScheduleSpec, runner Runner) (SchedulePlan, error) {
	plan, err := BuildSchedulePlan(goos, spec)
	if err != nil {
		return plan, err
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	var firstErr error
	for _, cmd := range plan.Disable {
		if err := runner.Run(ctx, cmd.Name, cmd.Args...); err != nil && !cmd.IgnoreError && firstErr == nil {
			firstErr = err
		}
	}
	for _, f := range plan.Files {
		if err := os.Remove(f.Path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	return plan, firstErr
}

func writeScheduleFile(f ScheduleFile) error {
	if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
		return fmt.Errorf("create schedule directory: %w", err)
	}
	mode := f.Mode
	if mode == 0 {
		mode = 0o644
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.Path), ".s2o-schedule-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(f.Content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, f.Path); err != nil {
		return err
	}
	return os.Chmod(f.Path, mode)
}

// ScheduleFileState reports whether one generated scheduler file exists.
type ScheduleFileState struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

// InspectSchedule reports generated file paths and existence for status output.
func InspectSchedule(goos string, spec ScheduleSpec) (SchedulePlan, []ScheduleFileState, error) {
	plan, err := BuildSchedulePlan(goos, spec)
	if err != nil {
		return plan, nil, err
	}
	out := make([]ScheduleFileState, 0, len(plan.Files))
	for _, f := range plan.Files {
		_, err := os.Stat(f.Path)
		out = append(out, ScheduleFileState{Path: f.Path, Exists: err == nil})
	}
	return plan, out, nil
}
