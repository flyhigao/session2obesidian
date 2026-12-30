package app

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/llm"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/redact"
)

const (
	titleUserLineLimit    = 5
	titleUserMessageLimit = 5
)

// firstUserMessagesForTitle returns up to limit non-empty effective user
// messages after redaction. These are the only conversation fragments sent to
// the title model.
func firstUserMessagesForTitle(messages []model.Message, limit int) []string {
	return firstUserMessagesForTitleWithEngine(messages, limit, redact.DefaultEngine())
}

func firstUserMessagesForTitleWithEngine(messages []model.Message, limit int, engine *redact.Engine) []string {
	if limit <= 0 {
		limit = titleUserMessageLimit
	}
	if engine == nil {
		engine = redact.DefaultEngine()
	}
	out := make([]string, 0, limit)
	for _, m := range messages {
		if !strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			continue
		}
		text := strings.TrimSpace(engine.Text(m.Text).Text)
		if text == "" {
			continue
		}
		out = append(out, text)
		if len(out) == limit {
			break
		}
	}
	return out
}

// conversationForTitleWithEngine selects the user's key inputs: the first 10
// and the last 10 non-empty user messages, in original order and without
// duplicates when there are 20 or fewer. Assistant messages are not sent.
func conversationForTitleWithEngine(messages []model.Message, engine *redact.Engine) []llm.ConversationMessage {
	if engine == nil {
		engine = redact.DefaultEngine()
	}
	users := make([]string, 0, len(messages))
	for _, m := range messages {
		if !strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			continue
		}
		text := strings.TrimSpace(engine.Text(m.Text).Text)
		if text != "" {
			users = append(users, text)
		}
	}
	indices := make([]int, 0, 20)
	if len(users) <= 20 {
		for i := range users {
			indices = append(indices, i)
		}
	} else {
		for i := 0; i < 10; i++ {
			indices = append(indices, i)
		}
		for i := len(users) - 10; i < len(users); i++ {
			indices = append(indices, i)
		}
	}
	out := make([]llm.ConversationMessage, 0, len(indices))
	seen := make(map[string]bool, len(indices))
	for _, i := range indices {
		text := users[i]
		if seen[text] {
			continue
		}
		seen[text] = true
		out = append(out, llm.ConversationMessage{Role: "user", Text: text})
	}
	return out
}

func (a *App) generateSessionTitle(conversation []llm.ConversationMessage) (string, error) {
	key, err := a.Cfg.TitleModel.ResolveAPIKey()
	if err != nil {
		return "", fmt.Errorf("title model: %w", err)
	}
	timeout := time.Duration(a.Cfg.TitleModel.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = llm.DefaultTimeout
	}
	client := llm.NewClientWithFallbacks(a.Cfg.TitleModel.BaseURL, a.Cfg.TitleModel.FallbackBaseURLs, a.Cfg.TitleModel.Model, key, timeout, a.Cfg.TitleModel.InsecureSkipVerify)
	client.ChatTemplateKwargs = a.Cfg.TitleModel.ChatTemplateKwargs
	client.ReasoningEffort = a.Cfg.TitleModel.ReasoningEffort
	title, err := client.SummarizeConversationTitle(context.Background(), conversation)
	if err != nil {
		log.Printf("s2o: title model failed: %v", err)
		return "", fmt.Errorf("title model: %w", err)
	}
	return title, nil
}

// fallbackTitleFromMessages derives a title for sessions whose source has no
// title: the first five non-empty lines of the first effective user message,
// after redaction. Lines are joined into one line for use in note headings and
// path slugs.
func fallbackTitleFromMessages(messages []model.Message) string {
	return fallbackTitleFromMessagesWithEngine(messages, redact.DefaultEngine())
}

func fallbackTitleFromMessagesWithEngine(messages []model.Message, engine *redact.Engine) string {
	if engine == nil {
		engine = redact.DefaultEngine()
	}
	for _, m := range messages {
		if !strings.EqualFold(strings.TrimSpace(m.Role), "user") {
			continue
		}
		redacted := engine.Text(m.Text).Text
		if title := titleFromUserText(redacted); title != "" {
			return title
		}
	}
	return ""
}

func titleFromUserText(text string) string {
	lines := make([]string, 0, titleUserLineLimit)
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.Join(strings.Fields(rawLine), " ")
		if line == "" {
			continue
		}
		lines = append(lines, line)
		if len(lines) == titleUserLineLimit {
			break
		}
	}
	return strings.Join(lines, " ")
}
