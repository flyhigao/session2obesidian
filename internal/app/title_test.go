package app

import (
	"fmt"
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

func TestConversationForTitleSelectsFirstAndLastTenUsers(t *testing.T) {
	msgs := make([]model.Message, 0, 52)
	for i := 1; i <= 25; i++ {
		msgs = append(msgs,
			model.Message{ID: fmt.Sprintf("u%d", i), Role: "user", Text: fmt.Sprintf("user-%02d", i)},
			model.Message{ID: fmt.Sprintf("a%d", i), Role: "assistant", Text: "assistant-ignored"},
		)
	}
	got := conversationForTitleWithEngine(msgs, nil)
	if len(got) != 20 {
		t.Fatalf("got %d messages, want 20: %#v", len(got), got)
	}
	for i, m := range got {
		if m.Role != "user" {
			t.Fatalf("got role %q at %d", m.Role, i)
		}
		want := fmt.Sprintf("user-%02d", i+1)
		if i >= 10 {
			want = fmt.Sprintf("user-%02d", i+6)
		}
		if m.Text != want {
			t.Fatalf("message %d = %q, want %q", i, m.Text, want)
		}
	}
	overlap := conversationForTitleWithEngine(msgs[:30], nil) // 15 user messages
	if len(overlap) != 15 {
		t.Fatalf("overlap selection got %d, want 15", len(overlap))
	}
	seen := map[string]bool{}
	for _, m := range overlap {
		if seen[m.Text] {
			t.Fatalf("duplicate selected message %q", m.Text)
		}
		seen[m.Text] = true
	}
}
