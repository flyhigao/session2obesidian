package render

import (
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/model"
)

func TestRenderRawNoteUsesExplicitTagsOverMatches(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base := RawNoteInput{
		Ref: model.SessionRef{
			Agent: "pi", SourceID: "s1", SourcePath: "/tmp/s1.jsonl",
			Title: "标签测试", CreatedAt: now, SourceKind: model.KindMain,
		},
		Messages: []model.Message{{ID: "m1", Role: "user", Text: "hello", Time: now}},
		Matches: []knowledge.Match{{
			Concept: knowledge.Concept{
				ID: "c1", Name: "Go", Tag: "旧匹配/Go", Category: "technology", Target: "技术/Go",
			},
		}},
		Location: time.UTC,
	}
	withExplicit := base
	withExplicit.Tags = []string{" 技术/Go ", "技术/Go", "", "主题/Obsidian"}
	note, err := RenderRawNote(withExplicit)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(note, "旧匹配/Go") {
		t.Fatalf("explicit Tags should replace legacy match tags:\n%s", note)
	}
	if !strings.Contains(note, "- 技术/Go") || !strings.Contains(note, "- 主题/Obsidian") {
		t.Fatalf("explicit tags missing:\n%s", note)
	}
	// tech_stack projection still comes from matches even with explicit tags.
	if !strings.Contains(note, "[[技术/Go]]") {
		t.Fatalf("tech_stack projection lost:\n%s", note)
	}

	empty := base
	empty.Tags = []string{}
	note, err = RenderRawNote(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(note, "旧匹配/Go") {
		t.Fatalf("empty explicit Tags must not fall back to match tags:\n%s", note)
	}

	legacy := base
	legacy.Tags = nil
	note, err = RenderRawNote(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "- 旧匹配/Go") {
		t.Fatalf("nil Tags should preserve legacy match tags:\n%s", note)
	}
}
