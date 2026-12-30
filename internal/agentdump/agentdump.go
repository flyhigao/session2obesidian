package agentdump

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/source"
)

type Client struct {
	Binary  string
	Timeout time.Duration
}

type Export struct {
	ID       string          `json:"id"`
	Messages []ExportMessage `json:"messages"`
}

type ExportMessage struct {
	ID    string       `json:"id"`
	Role  string       `json:"role"`
	Parts []ExportPart `json:"parts"`
}

type ExportPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type Signature struct {
	ID   string
	Role string
}

func New(binary string, timeoutSeconds int) *Client {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 60
	}
	return &Client{Binary: binary, Timeout: time.Duration(timeoutSeconds) * time.Second}
}

func (c *Client) Check(ctx context.Context) error {
	if c.Binary == "" {
		return errors.New("agent-dump path is empty")
	}
	if _, err := os.Stat(c.Binary); err != nil {
		return fmt.Errorf("agent-dump not found at %s: %w", c.Binary, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Binary, "--version")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.TempDir(), "LANG=C.UTF-8", "NO_COLOR=1"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("agent-dump --version failed: %w", err)
	}
	if !strings.Contains(string(out), "agent-dump") {
		return fmt.Errorf("unexpected agent-dump --version output")
	}
	return nil
}

// Export runs agent-dump against an isolated copy of the one source session.
// The original source file is never touched and no user credentials are passed.
func (c *Client) Export(ctx context.Context, ref model.SessionRef) (*Export, error) {
	if c.Binary == "" {
		return nil, errors.New("agent-dump path is empty")
	}
	work, err := os.MkdirTemp("", "s2o-agentdump-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	for _, d := range []string{"home/.config", "tmp", "out", "pi", "dsh/sessions"} {
		if err := os.MkdirAll(filepath.Join(work, filepath.FromSlash(d)), 0o700); err != nil {
			return nil, err
		}
	}
	uri := ""
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(work, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(work, "home", ".config"),
		"TMPDIR=" + filepath.Join(work, "tmp"),
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"NO_COLOR=1",
	}
	switch ref.Agent {
	case "pi":
		src, err := os.ReadFile(ref.SourcePath)
		if err != nil {
			return nil, fmt.Errorf("read Pi source: %w", err)
		}
		dst := filepath.Join(work, "pi", "session.jsonl")
		if err := os.WriteFile(dst, src, 0o600); err != nil {
			return nil, err
		}
		env = append(env,
			"PI_CODING_AGENT_SESSION_DIR="+filepath.Join(work, "pi"),
			"PI_HOME="+filepath.Join(work, "home"),
			"DSH_HOME="+filepath.Join(work, "empty-dsh"),
		)
		uri = "pi://" + ref.SourceID
	case "dsh":
		if ref.DSHRelPath == "" {
			return nil, errors.New("DSH session is missing its relative log path")
		}
		rel := filepath.FromSlash(ref.DSHRelPath)
		if strings.Contains(rel, "..") || filepath.IsAbs(rel) {
			return nil, errors.New("invalid DSH relative path")
		}
		base := filepath.Base(rel)
		if ref.FormatVersion >= 4 {
			// Transform to the uncompressed .jsonl sibling path with same directory.
			stem := strings.TrimSuffix(base, ".zstd")
			dstRel := filepath.Join(filepath.Dir(rel), stem)
			dst := filepath.Join(work, "dsh", "sessions", dstRel)
			if err := source.TransformV4Log(ref.SourcePath, ref.DSHCompressed, dst); err != nil {
				return nil, fmt.Errorf("prepare DSH v4 log: %w", err)
			}
		} else {
			src, err := os.ReadFile(ref.SourcePath)
			if err != nil {
				return nil, fmt.Errorf("read DSH source: %w", err)
			}
			dst := filepath.Join(work, "dsh", "sessions", rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(dst, src, 0o600); err != nil {
				return nil, err
			}
		}
		env = append(env, "DSH_HOME="+filepath.Join(work, "dsh"))
		uri = "dsh://" + ref.SourceID
	default:
		return nil, fmt.Errorf("unsupported agent %q", ref.Agent)
	}

	outDir := filepath.Join(work, "out")
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Binary, "export", uri, "--format", "json", "--output", outDir)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("agent-dump export timed out after %s", c.Timeout)
		}
		msg := sanitizeStderr(stderr.String())
		if msg == "" {
			msg = sanitizeStderr(stdout.String())
		}
		if r := []rune(msg); len(r) > 300 {
			msg = string(r[:300])
		}
		return nil, fmt.Errorf("agent-dump export failed: %v: %s", runErr, msg)
	}
	files, err := findJSON(outDir)
	if err != nil {
		return nil, err
	}
	if len(files) != 1 {
		return nil, fmt.Errorf("agent-dump export produced %d JSON files (want 1)", len(files))
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		return nil, err
	}
	var ex Export
	if err := json.Unmarshal(b, &ex); err != nil {
		return nil, fmt.Errorf("parse agent-dump JSON: %w", err)
	}
	return &ex, nil
}

func findJSON(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(strings.ToLower(d.Name()), ".json") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

func sanitizeStderr(s string) string {
	s = strings.TrimSpace(s)
	// Keep only the first few lines; scratch and never include env values.
	lines := strings.Split(s, "\n")
	if len(lines) > 3 {
		lines = lines[:3]
	}
	return strings.Join(lines, " | ")
}

// SignatureOfExport returns user/assistant messages that contain at least one
// non-whitespace text part, ignoring DSH synthetic streaming messages.
func SignatureOfExport(ex *Export) []Signature {
	var out []Signature
	for _, m := range ex.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		if strings.HasPrefix(m.ID, "dsh-step-") {
			continue
		}
		hasText := false
		for _, p := range m.Parts {
			if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
				hasText = true
				break
			}
		}
		if !hasText {
			continue
		}
		out = append(out, Signature{ID: m.ID, Role: m.Role})
	}
	return out
}

func SignatureOfRaw(msgs []model.Message) []Signature {
	out := make([]Signature, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, Signature{ID: m.ID, Role: m.Role})
	}
	return out
}

func FilterSignature(sig []Signature, ignoredIDs []string) []Signature {
	if len(ignoredIDs) == 0 {
		return sig
	}
	ignored := make(map[string]bool, len(ignoredIDs))
	for _, id := range ignoredIDs {
		ignored[id] = true
	}
	out := make([]Signature, 0, len(sig))
	for _, s := range sig {
		if ignored[s.ID] {
			continue
		}
		out = append(out, s)
	}
	return out
}

func SameSignature(a, b []Signature) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
