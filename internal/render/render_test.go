package render

import (
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/model"
)

func TestRawNoteRelPathHierarchy(t *testing.T) {
	loc := time.UTC
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ref := model.SessionRef{
		Agent:     "dsh",
		SourceID:  "758a2c74-1111-2222-3333-444455556666",
		Cwd:       "/home/gao/temp",
		Title:     "评估 /home/gao/temp/fcitx5 floating input disable",
		CreatedAt: created,
	}
	got := RawNoteRelPath(ref, "gao-linux", loc, created, "raw-sessions")
	want := "raw-sessions/gao-linux/home-gao-temp/评估-home-gao-temp-fcitx5-floating-input-disable-202601-dsh-758a2c74.md"
	if got != want {
		t.Fatalf("RawNoteRelPath=%q want %q", got, want)
	}

	// DSH cwd escapes (spaces/unicode -> ~XXXX) must not be double-escaped.
	ref.Cwd = "/home/gao/中文 目录"
	got = RawNoteRelPath(ref, "gao-linux", loc, created, "raw-sessions")
	if strings.Contains(got, "~007E") || strings.ContainsAny(got, " 中") {
		t.Fatalf("cwd slug was not preserved safely: %q", got)
	}
	if !strings.Contains(got, "~0020") {
		t.Fatalf("expected escaped space in cwd slug, got %q", got)
	}
}

func TestTitleSlugAndShortID(t *testing.T) {
	if got, want := TitleSlug("  评估 /home/gao/temp/fcitx5 floating input disable  "), "评估-home-gao-temp-fcitx5-floating-input-disable"; got != want {
		t.Fatalf("TitleSlug=%q want %q", got, want)
	}
	if got := TitleSlug("   !!!   "); got != "untitled" {
		t.Fatalf("TitleSlug fallback=%q", got)
	}
	long := strings.Repeat("长", 70) + "abc"
	if got := TitleSlug(long); len([]rune(got)) > 64 {
		t.Fatalf("TitleSlug too long: %d runes", len([]rune(got)))
	}
	if got, want := ShortID("758a2c74-1111-2222-3333-444455556666"), "758a2c74"; got != want {
		t.Fatalf("ShortID=%q want %q", got, want)
	}
	if got, want := ShortID("pi-empty"), "pi-empty"; got != want {
		t.Fatalf("ShortID short=%q want %q", got, want)
	}
	if got := ShortID(""); got == "" {
		t.Fatal("ShortID empty returned empty")
	}
}

func TestShortIDCandidatesAvoidSharedPrefix(t *testing.T) {
	a := ShortIDCandidates("01a11a20-c465-73d1-9511-5b3c380ef38f")
	b := ShortIDCandidates("01a11a20-f1d6-7753-9ae3-a614b7fa0da9")
	if len(a) < 2 || len(b) < 2 {
		t.Fatalf("expected multiple candidates: a=%v b=%v", a, b)
	}
	if a[0] != b[0] || a[0] != "01a11a20" {
		t.Fatalf("first candidates should share the 8-char prefix, got a=%v b=%v", a, b)
	}
	if a[1] == b[1] {
		t.Fatalf("second candidates should differ, both=%q", a[1])
	}
	ref := model.SessionRef{
		Agent:     "pi",
		SourceID:  "01a11a20-c465-73d1-9511-5b3c380ef38f",
		Cwd:       "/home/gao",
		Title:     "test",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	paths := RawNoteRelPathCandidates(ref, "dev", time.UTC, ref.CreatedAt, "raw-sessions")
	if len(paths) != len(a) {
		t.Fatalf("candidate paths=%d ids=%d", len(paths), len(a))
	}
	if !strings.HasSuffix(paths[0], "-202601-pi-01a11a20.md") || !strings.HasSuffix(paths[1], "-202601-pi-01a11a20-c46.md") {
		t.Fatalf("unexpected candidate paths: %v", paths[:2])
	}
}

func TestProjectNoteRelPathRejectsTraversal(t *testing.T) {
	if got := ProjectNoteRelPath(config.Project{Name: "Demo", ProjectNote: "../outside.md"}); got != "02-Projects/Demo.md" {
		t.Fatalf("got %q", got)
	}
	if got := ProjectNoteRelPath(config.Project{Name: "Demo", ProjectNote: "/notes/demo.md"}); got != "notes/demo.md" {
		t.Fatalf("got %q", got)
	}
	if got := ProjectNoteRelPath(config.Project{Name: "Demo", ProjectNote: "a/../b"}); got != "b.md" {
		t.Fatalf("got %q", got)
	}
}
