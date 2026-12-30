package knowledge

import (
	"testing"

	"github.com/flyhigao/session2obesidian/internal/model"
)

func TestMentionsConceptRejectsNegationCodeAndQuotes(t *testing.T) {
	redis := Concept{ID: "redis", Name: "Redis", Category: "technology", Aliases: []string{"redis cache"}}
	sqlite := Concept{ID: "sqlite", Name: "SQLite", Category: "technology"}
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"affirmative", "We use Redis for session caching.", true},
		{"chinese affirmative", "我们使用 Redis 做缓存。", true},
		{"english negation", "We do not use Redis for caching.", false},
		{"english no longer", "Redis is no longer used in this project.", false},
		{"english not only exception", "Not only Redis but also SQLite stores data here.", true},
		{"english contrast negation", "We use SQLite, not Redis.", false},
		{"chinese negation", "不要使用 Redis 处理这个队列。", false},
		{"chinese no longer", "Redis 不再使用。", false},
		{"inline code", "Run `Redis` only as an example.", false},
		{"fenced code", "```\nRedis example\n```", false},
		{"quote", "> Redis quoted example", false},
		{"mixed prose and code", "We use Redis; the command is `redis-cli ping`.", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MentionsConcept(model.Message{Text: tc.text}, redis)
			if got != tc.want {
				t.Fatalf("MentionsConcept(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
	if !MentionsConcept(model.Message{Text: "Run `Redis` as an example, but prefer SQLite."}, sqlite) {
		t.Fatal("concept mentioned in prose next to inline code should still match")
	}
}

func TestDetectRelationsRequiresSameMessageCoOccurrence(t *testing.T) {
	v := &Vocab{
		Version: 1,
		Concepts: []Concept{
			{ID: "go", Name: "Go", Category: "technology", Target: "04-Technologies/Go.md", Tag: "技术/Go"},
			{ID: "linux", Name: "Linux", Category: "technology", Target: "04-Technologies/Linux.md", Tag: "技术/Linux"},
			{ID: "git", Name: "Git", Category: "technology", Target: "04-Technologies/Git.md", Tag: "技术/Git"},
		},
		Relations: []Relation{
			{ID: "runs-on", Name: "运行于", SourceType: "technology", TargetType: "technology", Cardinality: "many", Projection: "runs_on"},
		},
	}
	msgs := []model.Message{
		{ID: "m1", Text: "We adopted Go for the service."},
		{ID: "m2", Text: "The build host runs Linux."},
		{ID: "m3", Text: "Git and Linux are used together, not Go."},
	}
	matches := Detect(msgs, v)
	got := DetectRelations(msgs, v, matches)
	if len(got) != 2 {
		t.Fatalf("expected only the two directional relations for the co-occurring git/linux pair, got %d: %+v", len(got), got)
	}
	for _, rm := range got {
		if rm.Relation.ID != "runs-on" {
			t.Fatalf("unexpected relation: %+v", rm)
		}
		if !((rm.Source.ID == "git" && rm.Target.ID == "linux") || (rm.Source.ID == "linux" && rm.Target.ID == "git")) {
			t.Fatalf("relation should not join concepts that never co-occurred: %+v", rm)
		}
		if len(rm.Evidence) != 1 || rm.Evidence[0] != "m3" {
			t.Fatalf("relation evidence = %v, want [m3]", rm.Evidence)
		}
	}
	// A single message mentioning both source and target is enough, even if
	// the surrounding relation is not asserted as a sentence.
	msgs = append(msgs, model.Message{ID: "m4", Text: "Go services run on Linux hosts."})
	got = DetectRelations(msgs, v, Detect(msgs, v))
	var sawGoLinux bool
	for _, rm := range got {
		if rm.Source.ID == "go" && rm.Target.ID == "linux" {
			sawGoLinux = true
			if len(rm.Evidence) != 1 || rm.Evidence[0] != "m4" {
				t.Fatalf("go-linux relation evidence = %v, want [m4]", rm.Evidence)
			}
		}
	}
	if !sawGoLinux {
		t.Fatalf("expected go->linux relation from co-occurring message, got %+v", got)
	}
}

func TestNegationScopedToClause(t *testing.T) {
	goConcept := Concept{ID: "go", Name: "Go", Category: "technology"}
	if !MentionsConcept(model.Message{Text: "We do not use Go on Windows. On Linux we use Go."}, goConcept) {
		t.Fatal("negated clause must not hide a later affirmative mention")
	}
	if MentionsConcept(model.Message{Text: "We do not use Go on Windows; Go is not supported."}, goConcept) {
		t.Fatal("both clauses negate Go")
	}
}

func TestValidateRejectsUnsafeConceptFields(t *testing.T) {
	base := func() *Vocab {
		return &Vocab{Version: 1, Concepts: []Concept{{ID: "x", Name: "X", Category: "technology", Target: "04-Technologies/X.md", Tag: "技术/X"}}}
	}
	cases := []struct {
		name string
		mut  func(*Vocab)
	}{
		{"name newline", func(v *Vocab) { v.Concepts[0].Name = "X\n## forged" }},
		{"target traversal", func(v *Vocab) { v.Concepts[0].Target = "../outside.md" }},
		{"target wikilink", func(v *Vocab) { v.Concepts[0].Target = "a|b.md" }},
		{"tag pipe", func(v *Vocab) { v.Concepts[0].Tag = "技术/X|Y" }},
		{"alias newline", func(v *Vocab) { v.Concepts[0].Aliases = []string{"x\ny"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := base()
			tc.mut(v)
			if err := v.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
