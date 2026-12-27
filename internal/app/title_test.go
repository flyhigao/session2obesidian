package app

import (
	"strings"
	"testing"

	"github.com/flyhigao/session2obesidian/internal/model"
)

func TestFirstUserMessagesForTitle(t *testing.T) {
	msgs := []model.Message{
		{ID: "u0", Role: "user", Text: "   "},
		{ID: "a1", Role: "assistant", Text: "assistant text"},
		{ID: "u1", Role: "user", Text: "first token=sk-aaaaaaaaaaaaaaaaaaaa"},
		{ID: "u2", Role: "user", Text: "second"},
		{ID: "u3", Role: "user", Text: "third"},
		{ID: "u4", Role: "user", Text: "fourth"},
		{ID: "u5", Role: "user", Text: "fifth"},
		{ID: "u6", Role: "user", Text: "sixth"},
	}
	got := firstUserMessagesForTitle(msgs, 5)
	if len(got) != 5 {
		t.Fatalf("got %d messages: %#v", len(got), got)
	}
	joined := strings.Join(got, "|")
	for _, want := range []string{"first token=[REDACTED:API_KEY]", "second", "third", "fourth", "fifth"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "assistant text") || strings.Contains(joined, "sixth") || strings.Contains(joined, "sk-aaaaaaaaaaaaaaaaaaaa") {
		t.Fatalf("unexpected content in %q", joined)
	}
}
