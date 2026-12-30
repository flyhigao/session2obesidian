package tagging

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/store"
)

type fakeCompleter struct {
	calls   int
	lastSys string
	lastUsr string
	reply   func(system, user string) (string, error)
}

func (f *fakeCompleter) Complete(_ context.Context, system, user string, _ int) (string, error) {
	f.calls++
	f.lastSys = system
	f.lastUsr = user
	return f.reply(system, user)
}

func testEntries() []store.TechTaxonomyEntry {
	return []store.TechTaxonomyEntry{
		{CanonicalID: "tech_go", Source: "technology-taxonomy", Name: "Go", DisplayName: "Go", Tag: "技术/Go", Aliases: []string{"Golang"}, Popularity: "Very common", Description: "Go language"},
		{CanonicalID: "tech_pg", Source: "technology-taxonomy", Name: "PostgreSQL", DisplayName: "PostgreSQL", Tag: "技术/PostgreSQL", Aliases: []string{"Postgres"}},
		{CanonicalID: "tech_linux", Source: "technology-taxonomy", Name: "Linux", DisplayName: "Linux", Tag: "技术/Linux"},
		{CanonicalID: "gh_topic:obsidian", Source: "github-explore", Name: "Obsidian", DisplayName: "Obsidian", Tag: "主题/Obsidian", Category: "topic"},
	}
}

func openTagTestStore(t *testing.T, entries []store.TechTaxonomyEntry) (*store.Store, int64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.ReplaceTechTaxonomy(entries, "tax-v1", map[string]int{"stored_entries": len(entries)}, "2026-10-07T00:00:00Z"); err != nil {
		t.Fatalf("replace taxonomy: %v", err)
	}
	id, err := st.InsertSession(store.Session{
		Agent: "pi", SourceID: "sess-tag-1", SourcePath: "/tmp/sess", SourceKind: "main",
		Project: "demo", Title: "Go 与 PostgreSQL 部署", Status: store.StatusArchived,
		SourceHash: "src-1", RawPath: "raw-sessions/device/demo/go.md",
	})
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if err := st.SaveMessages(id, []store.Message{
		{MessageID: "m1", Seq: 1, Role: "user", RedactedText: "我们后端用 Go 和 PostgreSQL 部署在 Linux 上，偶尔看 Obsidian 笔记。"},
		{MessageID: "m2", Seq: 2, Role: "assistant", RedactedText: "可以先用 Golang 写服务，再接 Postgres。"},
	}); err != nil {
		t.Fatalf("save messages: %v", err)
	}
	return st, id
}

func testTagger(st *store.Store, client Completer) *Tagger {
	cfg := config.TaxonomyConfig{
		Enabled: true, MaxChunkRunes: 12000, MaxPrimaryTags: 5, MaxSupportingTags: 3,
		MinConfidence: 0.5, PromptVersion: "tags-v4",
	}
	fallback := config.TitleModelConfig{BaseURL: "http://example.invalid/v1", Model: "fake", TimeoutSeconds: 10}
	return New(st, cfg, fallback, Options{Client: client})
}

func isFinalPrompt(system string) bool { return strings.Contains(system, "最终审核员") }

func TestModelLabelTracksReasoningAndTokenSettings(t *testing.T) {
	cfg := config.TaxonomyConfig{
		Enabled: true, ReasoningEffort: "low", ChunkMaxTokens: 8192, FinalMaxTokens: 4096,
		ChatTemplateKwargs: map[string]any{"enable_thinking": true},
	}
	fallback := config.TitleModelConfig{BaseURL: "http://example.invalid/v1", Model: "fake"}
	a := New(nil, cfg, fallback, Options{})
	first := a.modelLabel()
	if !strings.Contains(first, "reasoning=low") || !strings.Contains(first, "chunk_tokens=8192") || !strings.Contains(first, "final_tokens=4096") {
		t.Fatalf("label=%q", first)
	}
	cfg.ReasoningEffort = "xhigh"
	b := New(nil, cfg, fallback, Options{})
	if second := b.modelLabel(); second == first {
		t.Fatalf("reasoning change did not change label: %q", second)
	}
	cfg.ReasoningEffort = "low"
	cfg.ChunkMaxTokens = 16384
	c := New(nil, cfg, fallback, Options{})
	if third := c.modelLabel(); third == first {
		t.Fatalf("max_tokens change did not change label: %q", third)
	}
	cfg.ChunkMaxTokens = 8192
	cfg.ChatTemplateKwargs = map[string]any{"enable_thinking": false}
	d := New(nil, cfg, fallback, Options{})
	if fourth := d.modelLabel(); fourth == first {
		t.Fatalf("chat_template_kwargs change did not change label: %q", fourth)
	}
}

func TestGenerateUsesSemanticExtractionEvidenceAndFinalScreening(t *testing.T) {
	st, id := openTagTestStore(t, testEntries())
	fake := &fakeCompleter{reply: func(system, _ string) (string, error) {
		if isFinalPrompt(system) {
			return `FINAL|tech_go|primary|develop|0.96|m1|"Go 和 PostgreSQL 部署在 Linux 上"
FINAL|tech_pg|supporting|configure|0.9|m2|再接 Postgres
FINAL|gh_topic:obsidian|supporting|mention|0.99|m1|偶尔看 Obsidian 笔记`, nil
		}
		return `TAG|Golang|technology|primary|develop|0.96|m1|Go 和 PostgreSQL 部署在 Linux 上
TAG|Postgres|technology|supporting|configure|0.9|m2|再接 Postgres
TAG|Linux|technology|supporting|mention|0.99|m1|部署在 Linux
TAG|Obsidian|topic|supporting|mention|0.99|m1|偶尔看 Obsidian 笔记
TAG|Go|technology|primary|develop|0.99|m1|not in message`, nil
	}}
	tg := testTagger(st, fake)
	res, err := tg.Generate(context.Background(), id, "src-1", false)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if res.LLMCalls != 2 || res.Chunks != 1 || len(res.Tags) != 2 {
		t.Fatalf("result=%+v tags=%+v", res, res.Tags)
	}
	if !strings.Contains(fake.lastSys, "最终审核员") {
		t.Fatalf("last prompt was not final screen: %s", fake.lastSys)
	}
	tags, err := st.ListSessionTechTags(id)
	if err != nil {
		t.Fatalf("ListSessionTechTags: %v", err)
	}
	if len(tags) != 2 || tags[0].CanonicalID != "tech_go" || tags[0].Role != "primary" || tags[0].Action != "develop" {
		t.Fatalf("stored tags=%+v", tags)
	}
	if len(tags[0].EvidenceRefs) == 0 || tags[0].EvidenceRefs[0].Quote == "" {
		t.Fatalf("missing evidence refs: %+v", tags[0])
	}
	state, ok, err := st.GetSessionTagState(id)
	if err != nil || !ok || state.Status != "ok" || state.TaxonomyVersion != "tax-v1" {
		t.Fatalf("state=%+v ok=%v err=%v", state, ok, err)
	}
	needs, err := tg.NeedsGeneration(id, "src-1")
	if err != nil || needs {
		t.Fatalf("NeedsGeneration=%v err=%v", needs, err)
	}
	if needs, _ := tg.NeedsGeneration(id, "src-2"); !needs {
		t.Fatal("expected source hash change to require generation")
	}
	// Repeated non-forced call is skipped without LLM calls.
	callsBefore := fake.calls
	again, err := tg.Generate(context.Background(), id, "src-1", false)
	if err != nil || !again.Skipped || again.LLMCalls != 0 || fake.calls != callsBefore {
		t.Fatalf("again=%+v err=%v calls=%d", again, err, fake.calls)
	}
	// Forced rebuild reuses both the chunk and final caches.
	forced, err := tg.Generate(context.Background(), id, "src-1", true)
	if err != nil {
		t.Fatalf("forced Generate: %v", err)
	}
	if forced.CacheHits != 2 || forced.LLMCalls != 0 || len(forced.Tags) != 2 {
		t.Fatalf("forced=%+v", forced)
	}
}

func TestGenerateCreatesExtensionEntryAndEnforcesLimits(t *testing.T) {
	st, id := openTagTestStore(t, testEntries())
	fake := &fakeCompleter{reply: func(system, _ string) (string, error) {
		if isFinalPrompt(system) {
			return `FINAL|OpenWrt|primary|configure|0.92|m2|Golang 写服务`, nil
		}
		return `TAG|OpenWrt|technology|primary|configure|0.92|m2|Golang 写服务
TAG|Linux|technology|primary|configure|0.8|m1|部署在 Linux
TAG|Postgres|technology|supporting|debug|0.7|m2|再接 Postgres`, nil
	}}
	tg := testTagger(st, fake)
	res, err := tg.Generate(context.Background(), id, "src-1", false)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(res.Tags) != 1 || res.Tags[0].CanonicalID == "" || res.Tags[0].Tag != "技术/OpenWrt" || res.Tags[0].Source != "model-extension" {
		t.Fatalf("extension tags=%+v", res.Tags)
	}
	entries, err := st.ListTechTaxonomy()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Tag == "技术/OpenWrt" && e.Source == "model-extension" {
			found = true
		}
	}
	if !found {
		t.Fatalf("extension not persisted: %+v", entries)
	}
}

func TestGenerateFailureRecordsErrorAndKeepsOldTags(t *testing.T) {
	st, id := openTagTestStore(t, testEntries())
	good := &fakeCompleter{reply: func(system, _ string) (string, error) {
		if isFinalPrompt(system) {
			return `FINAL|tech_go|primary|develop|0.9|m1|我们后端用 Go`, nil
		}
		return `TAG|Go|technology|primary|develop|0.9|m1|我们后端用 Go`, nil
	}}
	tg := testTagger(st, good)
	if _, err := tg.Generate(context.Background(), id, "src-1", false); err != nil {
		t.Fatalf("seed Generate: %v", err)
	}
	if err := st.SaveMessages(id, []store.Message{{MessageID: "m1", Seq: 1, Role: "user", RedactedText: "改用 PostgreSQL"}}); err != nil {
		t.Fatalf("save messages: %v", err)
	}
	bad := &fakeCompleter{reply: func(_, _ string) (string, error) {
		return "", errors.New("model unavailable")
	}}
	tg2 := testTagger(st, bad)
	res, err := tg2.Generate(context.Background(), id, "src-1", true)
	if err == nil || !strings.Contains(err.Error(), "model unavailable") {
		t.Fatalf("expected model error, got err=%v res=%+v", err, res)
	}
	state, ok, _ := st.GetSessionTagState(id)
	if !ok || state.Status != "error" || state.Error == "" {
		t.Fatalf("state=%+v", state)
	}
	tags, _ := st.ListSessionTechTags(id)
	if len(tags) != 1 || tags[0].CanonicalID != "tech_go" {
		t.Fatalf("old tags should remain, got %+v", tags)
	}
}

func TestParseChunkResponseDropsUnsupportedEvidenceAndMention(t *testing.T) {
	r := newResolver(testEntries())
	full := map[string]string{"m1": normalizeEvidenceText("部署在 Linux 上，使用 \"Go\" 和 Postgres | 备注")}
	raw := "```\n" +
		`TAG|Go|technology|primary|develop|0|m1|使用 "Go" 和 Postgres | 备注
TAG|Linux|technology|supporting|mention|0.9|m1|部署在 Linux
TAG|Postgres|technology|supporting|configure|0.9|m1|fake quote
TAG|Obsidian|topic|supporting|configure|0.9|m1|使用 "Go"` +
		"\n```"
	out, err := parseChunkResponse(raw, map[string]bool{"m1": true}, full, r, 0.5)
	if err != nil || len(out) != 2 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if out[0].CanonicalID != "tech_go" || out[0].Confidence != 0.7 || out[1].Tag != "主题/Obsidian" {
		t.Fatalf("out=%+v", out)
	}
	if _, err := parseChunkResponse("not a tag line", map[string]bool{"m1": true}, full, r, 0.5); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestParseChunkResponseAcceptsMarkdownQuoteDifference(t *testing.T) {
	r := newResolver(testEntries())
	full := map[string]string{"m1": normalizeEvidenceText("**原因找到了：不是 `models.json` 的问题**")}
	raw := "TAG|Go|technology|primary|debug|0.9|m1|原因找到了：不是 models.json 的问题"
	out, err := parseChunkResponse(raw, map[string]bool{"m1": true}, full, r, 0.5)
	if err != nil || len(out) != 1 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestBuildChunksSplitsLongMessagesAndKeepsIDs(t *testing.T) {
	msgs := []store.Message{
		{MessageID: "a", Role: "user", RedactedText: strings.Repeat("测", 1200)},
		{MessageID: "b", Role: "assistant", RedactedText: "ok"},
	}
	chunks := buildChunks(msgs, 600)
	if len(chunks) < 3 {
		t.Fatalf("chunks=%d", len(chunks))
	}
	sawA, sawB := false, false
	for i, c := range chunks {
		if len(c.messageIDs) == 0 {
			t.Fatalf("chunk %d has no message ids", i)
		}
		sawA = sawA || c.messageIDs["a"]
		sawB = sawB || c.messageIDs["b"]
	}
	if !sawA || !sawB {
		t.Fatalf("lost message ids: a=%v b=%v", sawA, sawB)
	}
	parts := splitRunes(strings.Repeat("x", 120), 50)
	if len(parts) != 3 {
		t.Fatalf("splitRunes=%d", len(parts))
	}
}

func TestCompleteAndParseRetriesMalformedLineFormat(t *testing.T) {
	fake := &fakeCompleter{}
	fake.reply = func(_, _ string) (string, error) {
		if fake.calls == 1 {
			return "not a tag line", nil
		}
		return `TAG|Go|technology|primary|develop|0.9|m1|我们后端用 Go`, nil
	}
	r := newResolver(testEntries())
	full := map[string]string{"m1": normalizeEvidenceText("我们后端用 Go")}
	var raw string
	calls := 0
	var parsed []store.SessionTechTag
	err := (&Tagger{}).completeAndParse(context.Background(), fake, "sys", "user", 100, func(out string) error {
		var perr error
		parsed, perr = parseChunkResponse(out, map[string]bool{"m1": true}, full, r, 0.5)
		return perr
	}, &raw, &calls)
	if err != nil {
		t.Fatalf("completeAndParse: %v", err)
	}
	if calls != 2 || fake.calls != 2 || len(parsed) != 1 || parsed[0].Tag != "技术/Go" {
		t.Fatalf("calls=%d fake=%d parsed=%+v raw=%q", calls, fake.calls, parsed, raw)
	}
	if !strings.Contains(fake.lastUsr, "上一次输出格式不正确") || !strings.Contains(fake.lastUsr, "TAG|name") {
		t.Fatalf("retry prompt missing correction: %q", fake.lastUsr)
	}
}
