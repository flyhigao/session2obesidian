package redact

import (
	"regexp"
	"sort"
	"strings"
)

type rule struct {
	kind string
	re   *regexp.Regexp
	repl string
}

var rules = []rule{
	{"PRIVATE_KEY", regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`), "[REDACTED:PRIVATE_KEY]"},
	{"JWT", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`), "[REDACTED:JWT]"},
	{"GITHUB_TOKEN", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`), "[REDACTED:GITHUB_TOKEN]"},
	{"API_KEY", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`), "[REDACTED:API_KEY]"},
	{"AWS_ACCESS_KEY", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "[REDACTED:AWS_ACCESS_KEY]"},
	{"SLACK_TOKEN", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`), "[REDACTED:SLACK_TOKEN]"},
	{"BEARER_TOKEN", regexp.MustCompile(`(?i)\bAuthorization\s*:\s*Bearer\s+[A-Za-z0-9._~+/=-]{10,}`), "Authorization: Bearer [REDACTED:TOKEN]"},
	{"CONFIDENTIAL_VALUE", regexp.MustCompile(`(?i)\b(api[_-]?key|secret|token|password|passwd|pwd)\b\s*[:=]\s*["']?([A-Za-z0-9._~+/-]{12,})["']?`), "$1=[REDACTED:CONFIDENTIAL]"},
}

type Result struct {
	Text   string
	Counts map[string]int
}

func Text(s string) Result {
	counts := map[string]int{}
	out := s
	for _, r := range rules {
		out = r.re.ReplaceAllStringFunc(out, func(match string) string {
			counts[r.kind]++
			// For rules with capture-group replacements, use ReplaceAllString on the single match.
			if strings.Contains(r.repl, "$") {
				return r.re.ReplaceAllString(match, r.repl)
			}
			return r.repl
		})
	}
	return Result{Text: out, Counts: counts}
}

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
