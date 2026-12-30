package redact

import (
	"strings"
	"testing"
)

func TestDefaultRulesCatchJSONAndURLCredentials(t *testing.T) {
	cases := []string{
		`{"password": "abc123"}`,
		`{"Authorization": "Bearer abcdefghijklmnop"}`,
		`postgres://alice:hunter2@db.internal/app`,
		`api_key=abc123456`,
	}
	for _, in := range cases {
		out := Text(in).Text
		if out == in || !strings.Contains(out, "[REDACTED:") {
			t.Fatalf("not redacted: %q -> %q", in, out)
		}
	}
	out := Text(`{"password": "abc123"}`).Text
	if !strings.Contains(out, `"password": "[REDACTED:CONFIDENTIAL]"`) {
		t.Fatalf("json structure lost: %s", out)
	}
}

func TestCustomRuleReplacementDollarSemantics(t *testing.T) {
	eng, err := ParseRules([]byte(`version: test
rules:
  - id: PAIR
    pattern: '(\w+)=(\w+)'
    replacement: '[$2:$1]'
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := eng.Text("a=b").Text; got != "[b:a]" {
		t.Fatalf("got %q, want [b:a]", got)
	}
	if got := eng.Text("a=b c=d").Text; got != "[b:a] [d:c]" {
		t.Fatalf("got %q", got)
	}
}
