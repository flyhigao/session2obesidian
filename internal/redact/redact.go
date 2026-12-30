package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// RuleSpec is the serialized, reviewed redaction rule format. Rules files may
// be YAML or JSON and are validated strictly before use.
type RuleSpec struct {
	ID          string `yaml:"id" json:"id"`
	Pattern     string `yaml:"pattern" json:"pattern"`
	Flags       string `yaml:"flags,omitempty" json:"flags,omitempty"`
	Replacement string `yaml:"replacement,omitempty" json:"replacement,omitempty"`
}

// RulesFile is a versioned rule set. Its version and hash are recorded in
// management blocks and rule check reports.
type RulesFile struct {
	Version string     `yaml:"version" json:"version"`
	Rules   []RuleSpec `yaml:"rules" json:"rules"`
}

type compiledRule struct {
	id   string
	re   *regexp.Regexp
	repl string
}

// Engine is an immutable compiled redaction rule set.
type Engine struct {
	version string
	hash    string
	rules   []compiledRule
	rawJSON string
}

func defaultRulesFile() RulesFile {
	return RulesFile{
		Version: "1",
		Rules: []RuleSpec{
			{ID: "PRIVATE_KEY", Pattern: `(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`, Replacement: "[REDACTED:PRIVATE_KEY]"},
			{ID: "JWT", Pattern: `\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`, Replacement: "[REDACTED:JWT]"},
			{ID: "GITHUB_TOKEN", Pattern: `\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`, Replacement: "[REDACTED:GITHUB_TOKEN]"},
			{ID: "API_KEY", Pattern: `\bsk-[A-Za-z0-9_-]{16,}\b`, Replacement: "[REDACTED:API_KEY]"},
			{ID: "AWS_ACCESS_KEY", Pattern: `\bAKIA[0-9A-Z]{16}\b`, Replacement: "[REDACTED:AWS_ACCESS_KEY]"},
			{ID: "SLACK_TOKEN", Pattern: `\bxox[baprs]-[A-Za-z0-9-]{10,}\b`, Replacement: "[REDACTED:SLACK_TOKEN]"},
			{ID: "URL_CREDENTIAL", Pattern: `(?i)\b([a-z][a-z0-9+.-]*://)([^/\s:@]+):([^/\s@]+)@`, Replacement: `$1$2:[REDACTED:URL_CREDENTIAL]@`},
			{ID: "BEARER_TOKEN_JSON", Pattern: `(?i)["']Authorization["']\s*:\s*["']Bearer\s+[^"'\s]{10,}["']`, Replacement: `"Authorization": "Bearer [REDACTED:TOKEN]"`},
			{ID: "BEARER_TOKEN", Pattern: `(?i)\b['"]?Authorization['"]?\s*[:=]\s*['"]?Bearer\s+[A-Za-z0-9._~+/=-]{10,}`, Replacement: "Authorization: Bearer [REDACTED:TOKEN]"},
			{ID: "CONFIDENTIAL_JSON_DQ", Pattern: `(?i)["'](api[_-]?key|secret|token|password|passwd|pwd)["']\s*[:=]\s*"(?:[^"\\]|\\.)*"`, Replacement: `"$1": "[REDACTED:CONFIDENTIAL]"`},
			{ID: "CONFIDENTIAL_JSON_SQ", Pattern: `(?i)["'](api[_-]?key|secret|token|password|passwd|pwd)["']\s*[:=]\s*'(?:[^'\\]|\\.)*'`, Replacement: `"$1": "[REDACTED:CONFIDENTIAL]"`},
			{ID: "CONFIDENTIAL_VALUE", Pattern: `(?i)\b(api[_-]?key|secret|token|password|passwd|pwd)\b\s*[:=]\s*["']?([A-Za-z0-9._~+/-]{6,})["']?`, Replacement: "$1=[REDACTED:CONFIDENTIAL]"},
		},
	}
}

func compileRules(rf RulesFile) (*Engine, error) {
	rf.Version = strings.TrimSpace(rf.Version)
	if rf.Version == "" {
		return nil, fmt.Errorf("redaction rules: version is required")
	}
	if len(rf.Version) > 64 {
		return nil, fmt.Errorf("redaction rules: version is too long")
	}
	if len(rf.Rules) == 0 {
		return nil, fmt.Errorf("redaction rules: at least one rule is required")
	}
	seen := map[string]bool{}
	compiled := make([]compiledRule, 0, len(rf.Rules))
	for i, r := range rf.Rules {
		r.ID = strings.TrimSpace(r.ID)
		r.Pattern = strings.TrimSpace(r.Pattern)
		r.Flags = strings.TrimSpace(r.Flags)
		r.Replacement = strings.TrimSpace(r.Replacement)
		if r.ID == "" {
			return nil, fmt.Errorf("redaction rules[%d]: id is required", i)
		}
		for _, c := range r.ID {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
				return nil, fmt.Errorf("redaction rules[%d]: invalid id %q", i, r.ID)
			}
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("redaction rules: duplicate rule id %q", r.ID)
		}
		seen[r.ID] = true
		if r.Pattern == "" {
			return nil, fmt.Errorf("redaction rule %q: pattern is required", r.ID)
		}
		pattern := r.Pattern
		if r.Flags != "" {
			for _, f := range r.Flags {
				if !strings.ContainsRune("imsU", f) {
					return nil, fmt.Errorf("redaction rule %q: unsupported flag %q", r.ID, string(f))
				}
			}
			pattern = "(?" + r.Flags + ")" + pattern
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("redaction rule %q: invalid pattern: %v", r.ID, err)
		}
		repl := r.Replacement
		if repl == "" {
			repl = "[REDACTED:" + r.ID + "]"
		}
		rf.Rules[i] = RuleSpec{ID: r.ID, Pattern: r.Pattern, Flags: r.Flags, Replacement: repl}
		compiled = append(compiled, compiledRule{id: r.ID, re: re, repl: repl})
	}
	raw, err := json.Marshal(rf)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return &Engine{
		version: rf.Version,
		hash:    hex.EncodeToString(sum[:]),
		rules:   compiled,
		rawJSON: string(raw),
	}, nil
}

var defaultEngine = mustDefaultEngine()

func mustDefaultEngine() *Engine {
	e, err := compileRules(defaultRulesFile())
	if err != nil {
		panic(err)
	}
	return e
}

// DefaultRules returns a copy of the built-in rule file.
func DefaultRules() RulesFile {
	rf := defaultRulesFile()
	rf.Rules = append([]RuleSpec(nil), rf.Rules...)
	return rf
}

// DefaultEngine returns the built-in versioned redaction engine.
func DefaultEngine() *Engine { return defaultEngine }

// LoadEngine loads a versioned rule file from path, or returns the built-in
// engine when path is empty. Loading never modifies any managed notes.
func LoadEngine(path string) (*Engine, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return DefaultEngine(), nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("load redaction rules: %w", err)
	}
	var rf RulesFile
	if err := yaml.Unmarshal(b, &rf); err != nil {
		return nil, fmt.Errorf("parse redaction rules: %w", err)
	}
	return compileRules(rf)
}

// ParseRules parses YAML/JSON rule definitions from bytes.
func ParseRules(b []byte) (*Engine, error) {
	var rf RulesFile
	if err := yaml.Unmarshal(b, &rf); err != nil {
		return nil, fmt.Errorf("parse redaction rules: %w", err)
	}
	return compileRules(rf)
}

func (e *Engine) Version() string {
	if e == nil {
		return ""
	}
	return e.version
}

func (e *Engine) Hash() string {
	if e == nil {
		return ""
	}
	return e.hash
}

func (e *Engine) RuleIDs() []string {
	if e == nil {
		return nil
	}
	out := make([]string, 0, len(e.rules))
	for _, r := range e.rules {
		out = append(out, r.id)
	}
	return out
}

type Result struct {
	Text   string
	Counts map[string]int
}

func (e *Engine) Text(s string) Result {
	if e == nil {
		e = DefaultEngine()
	}
	counts := map[string]int{}
	out := s
	for _, r := range e.rules {
		matches := r.re.FindAllStringIndex(out, -1)
		if len(matches) == 0 {
			continue
		}
		counts[r.id] += len(matches)
		// Use regexp's native replacement expansion so capture references in
		// configured replacements ($1, ${name}) work correctly; literal dollars
		// are written as $$ by rule authors.
		out = r.re.ReplaceAllString(out, r.repl)
	}
	return Result{Text: out, Counts: counts}
}

// Scan reports rule matches in an existing document without rewriting it.
func (e *Engine) Scan(s string) map[string]int {
	return e.Text(s).Counts
}

// Text applies the built-in redaction engine.
func Text(s string) Result { return DefaultEngine().Text(s) }

func MergeCounts(dst, src map[string]int) {
	for k, v := range src {
		dst[k] += v
	}
}

func FormatCounts(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+itoa(counts[k]))
	}
	return strings.Join(parts, ", ")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
