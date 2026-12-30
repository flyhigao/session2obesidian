package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSummarizeSessionTitleRequestAndSanitize(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotAuth string
	var gotReq chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req chatRequest
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotReq = req
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"标题：修复 Go 标题生成。\n补充解释"}}]}`)
	}))
	defer srv.Close()

	client := NewClient(srv.URL+"/v1", "gpt-test", "secret-key", 5*time.Second, false)
	title, err := client.SummarizeSessionTitle(context.Background(), []string{
		"第一条消息 token=sk-aaaaaaaaaaaaaaaaaaaa",
		"第二条消息",
	})
	if err != nil {
		t.Fatalf("SummarizeSessionTitle: %v", err)
	}
	if title != "修复 Go 标题生成" {
		t.Fatalf("title=%q", title)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("path=%q", gotPath)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("auth=%q", gotAuth)
	}
	if gotReq.Model != "gpt-test" || len(gotReq.Messages) != 2 {
		t.Fatalf("request=%+v", gotReq)
	}
	if gotReq.Messages[0].Role != "system" || gotReq.Messages[1].Role != "user" {
		t.Fatalf("roles=%+v", gotReq.Messages)
	}
	content := gotReq.Messages[1].Content
	if strings.Contains(content, "sk-aaaaaaaaaaaaaaaaaaaa") || !strings.Contains(content, "[REDACTED:API_KEY]") {
		t.Fatalf("secret not redacted before request: %q", content)
	}
}

func TestTitleRequestIsBudgeted(t *testing.T) {
	var got chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"测试标题"}}]}`)
	}))
	defer srv.Close()
	conv := make([]ConversationMessage, 0, 20)
	for i := 0; i < 20; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		conv = append(conv, ConversationMessage{Role: role, Text: strings.Repeat("很长的一段对话内容", 100)})
	}
	client := NewClient(srv.URL, "gpt-test", "key", 5*time.Second, false)
	if _, err := client.SummarizeConversationTitle(context.Background(), conv); err != nil {
		t.Fatalf("SummarizeConversationTitle: %v", err)
	}
	if len(got.Messages) != 2 {
		t.Fatalf("messages=%d", len(got.Messages))
	}
	if n := len([]rune(got.Messages[1].Content)); n > maxTitleConversationRunes+500 {
		t.Fatalf("title request too large: %d runes", n)
	}
	if got.MaxTokens > 128 {
		t.Fatalf("max_tokens=%d, want <=128", got.MaxTokens)
	}
}

func TestSummarizeSessionTitleErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"message":"bad token=sk-bbbbbbbbbbbbbbbbbbbb"}}`)
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "gpt-test", "key", 5*time.Second, false)
	if _, err := client.SummarizeSessionTitle(context.Background(), []string{"hello"}); err == nil {
		t.Fatal("expected error")
	} else if strings.Contains(err.Error(), "sk-bbbbbbbbbbbbbbbbbbbb") {
		t.Fatalf("error leaked secret: %v", err)
	}
	if _, err := client.SummarizeSessionTitle(context.Background(), nil); err == nil {
		t.Fatal("expected error for no messages")
	}
}

func TestClientTLSInsecureSkipVerify(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"测试标题"}}]}`)
	}))
	defer srv.Close()

	secure := NewClient(srv.URL, "gpt-test", "key", 5*time.Second, false)
	if _, err := secure.SummarizeSessionTitle(context.Background(), []string{"hi"}); err == nil {
		t.Fatal("expected TLS verification failure")
	}
	insecure := NewClient(srv.URL, "gpt-test", "key", 5*time.Second, true)
	title, err := insecure.SummarizeSessionTitle(context.Background(), []string{"hi"})
	if err != nil || title != "测试标题" {
		t.Fatalf("title=%q err=%v", title, err)
	}
}

func TestSanitizeTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"  # 修复标题。  ", "修复标题"},
		{"```markdown\n标题：部署指南\n```", "部署指南"},
		{"1. Go 并发排查！", "Go 并发排查"},
		{`"带引号标题"`, "带引号标题"},
		{"-\t多行\t标题\n第二行", "多行 标题"},
	}
	for _, tc := range cases {
		if got := SanitizeTitle(tc.in); got != tc.want {
			t.Fatalf("SanitizeTitle(%q)=%q want %q", tc.in, got, tc.want)
		}
	}
}

func TestThinkingDisabledOnlyForDeepSeekEndpoints(t *testing.T) {
	if got := thinkingForTitleEndpoint("https://api.deepseek.com/v1"); got == nil || got.Type != "disabled" {
		t.Fatalf("deepseek thinking=%+v", got)
	}
	if got := thinkingForTitleEndpoint("https://example.com/v1"); got != nil {
		t.Fatalf("generic thinking=%+v", got)
	}
}

func TestChatTemplateKwargsForwarded(t *testing.T) {
	var got chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"测试标题"}}]}`)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "zxai", "key", 5*time.Second, false)
	client.ChatTemplateKwargs = map[string]any{"enable_thinking": false}
	if _, err := client.SummarizeSessionTitle(context.Background(), []string{"hello"}); err != nil {
		t.Fatalf("SummarizeSessionTitle: %v", err)
	}
	if got.ChatTemplateKwargs["enable_thinking"] != false {
		t.Fatalf("chat_template_kwargs=%+v", got.ChatTemplateKwargs)
	}
}

func TestCompleteForwardsReasoningEffortAndLargeMaxTokens(t *testing.T) {
	var got chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "zxai", "key", 5*time.Second, false)
	c.ReasoningEffort = "xhigh"
	out, err := c.Complete(context.Background(), "sys", "user", 16384)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if out != "ok" {
		t.Fatalf("out=%q", out)
	}
	if got.MaxTokens != 16384 {
		t.Fatalf("max_tokens=%d want 16384", got.MaxTokens)
	}
	if got.ReasoningEffort != "xhigh" {
		t.Fatalf("reasoning_effort=%q want xhigh", got.ReasoningEffort)
	}
}

func TestCompleteFallsBackToSecondEndpoint(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"error":{"message":"down"}}`)
	}))
	defer primary.Close()
	var calls int
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		var req chatRequest
		_ = json.Unmarshal(body, &req)
		if req.ChatTemplateKwargs == nil || req.ChatTemplateKwargs["enable_thinking"] != false {
			t.Errorf("chat_template_kwargs not forwarded: %+v", req.ChatTemplateKwargs)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"TAG|x|technology|primary|use|0.9|m1|quote"}}]}`)
	}))
	defer fallback.Close()

	c := NewClientWithFallbacks(primary.URL, []string{fallback.URL}, "zxai", "key", 5*time.Second, false)
	c.ChatTemplateKwargs = map[string]any{"enable_thinking": false}
	out, err := c.Complete(context.Background(), "sys", "user", 64)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if out != "TAG|x|technology|primary|use|0.9|m1|quote" || calls != 1 {
		t.Fatalf("out=%q calls=%d", out, calls)
	}
}

func TestCompleteFailsWhenAllEndpointsFail(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"bad"}}`)
	}))
	defer fallback.Close()
	c := NewClientWithFallbacks(primary.URL, []string{fallback.URL}, "zxai", "key", 5*time.Second, false)
	_, err := c.Complete(context.Background(), "sys", "user", 64)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "all configured endpoints failed") || !strings.Contains(err.Error(), "HTTP 503") || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("unexpected error: %v", err)
	}
}
