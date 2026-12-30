package taxonomy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func makeTopicsTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNormalizeMergesTopicsAndSpecialNames(t *testing.T) {
	tax := []byte(`{
		"taxonomy_version":"2026.10.7",
		"technologies":[
			{"canonical_id":"tech_py","name":"Python","slug":"python","description":"lang","popularity":"Very common","aliases":["Python3"]},
			{"canonical_id":"tech_c","name":"C","slug":"c","aliases":[]},
			{"canonical_id":"tech_cs","name":"C#","slug":"csharp","aliases":[]},
			{"canonical_id":"tech_cpp","name":"C++","slug":"cpp","aliases":[]},
			{"canonical_id":"tech_ts","name":"TypeScript","slug":"typescript","aliases":[]}
		]
	}`)
	topics := makeTopicsTar(t, map[string]string{
		"explore-ref/topics/python/index.md":   "---\ntopic: python\ndisplay_name: Python\nshort_description: Python language\naliases: py, python3\n---\n# Python\n",
		"explore-ref/topics/csharp/index.md":   "---\ntopic: csharp\ndisplay_name: C#\nshort_description: C sharp language\n---\n# C#\n",
		"explore-ref/topics/cpp/index.md":      "---\ntopic: cpp\ndisplay_name: C++\nshort_description: C plus plus\n---\n# C++\n",
		"explore-ref/topics/obsidian/index.md": "---\ntopic: obsidian\ndisplay_name: Obsidian\nshort_description: knowledge base\naliases: [obsidian-md]\n---\n# Obsidian\n",
		"explore-ref/topics/other/index.md":    "no front matter\n",
	})
	entries, version, counts, warnings, err := Normalize(tax, topics, "fallback", "ref")
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if version != "2026.10.7" {
		t.Fatalf("version=%q", version)
	}
	if counts["taxonomy_technologies"] != 5 || counts["github_topics"] != 5 || counts["github_topics_added"] != 2 {
		t.Fatalf("unexpected counts: %#v", counts)
	}
	if counts["github_topics_merged"] != 3 {
		t.Fatalf("merged=%d warnings=%v", counts["github_topics_merged"], warnings)
	}
	byID := map[string]storeEntry{}
	for _, e := range entries {
		byID[e.CanonicalID] = storeEntry{Name: e.Name, Tag: e.Tag, Source: e.Source, Aliases: strings.Join(e.Aliases, ",")}
	}
	// C#, C++ and C must remain distinct even though their plain words collide.
	if _, ok := byID["tech_c"]; !ok {
		t.Fatalf("missing C: %#v", byID)
	}
	if _, ok := byID["tech_cs"]; !ok {
		t.Fatalf("missing C#: %#v", byID)
	}
	if _, ok := byID["tech_cpp"]; !ok {
		t.Fatalf("missing C++: %#v", byID)
	}
	al := strings.ToLower(byID["tech_py"].Aliases)
	if !strings.Contains(al, "py") || !strings.Contains(al, "python3") {
		t.Fatalf("python aliases=%q", byID["tech_py"].Aliases)
	}
	obs, ok := byID["gh_topic:obsidian"]
	if !ok || obs.Tag != "主题/Obsidian" || obs.Source != "github-explore" {
		t.Fatalf("obsidian entry=%#v", obs)
	}
	if byID["tech_cs"].Tag != "技术/csharp" || byID["tech_cpp"].Tag != "技术/cpp" {
		t.Fatalf("special tags: cs=%q cpp=%q", byID["tech_cs"].Tag, byID["tech_cpp"].Tag)
	}
}

type storeEntry struct {
	Name, Tag, Source, Aliases string
}

func TestSyncDownloadsAndNormalizes(t *testing.T) {
	tax := []byte(`{"taxonomy_version":"2026.10.7","technologies":[{"canonical_id":"tech_py","name":"Python","slug":"python","aliases":["py"]}]}`)
	topics := makeTopicsTar(t, map[string]string{
		"explore-main/topics/obsidian/index.md": "---\ntopic: obsidian\ndisplay_name: Obsidian\nshort_description: notes\n---\n",
	})
	var taxHits, topicHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/taxonomy.json":
			taxHits++
			_, _ = w.Write(tax)
		case "/explore.tar.gz":
			topicHits++
			_, _ = w.Write(topics)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	res, err := Sync(context.Background(), Options{
		TechTaxonomyURL:     srv.URL + "/taxonomy.json",
		TechTaxonomyRelease: "2026.10.7",
		GitHubExploreURL:    srv.URL + "/explore.tar.gz",
		GitHubExploreRef:    "abcdef1234567890",
		Now:                 func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if taxHits != 1 || topicHits != 1 {
		t.Fatalf("hits tax=%d topics=%d", taxHits, topicHits)
	}
	if res.Version == "" || res.TaxonomyVersion != "2026.10.7" || res.DownloadedAt != now.Format(time.RFC3339) {
		t.Fatalf("result=%#v", res)
	}
	if len(res.Entries) != 2 || res.Counts["stored_entries"] != 2 || res.ExploreSHA256 == "" || res.TaxonomySHA256 == "" {
		t.Fatalf("entries/counts=%#v", res)
	}
}

func TestParseTopicsTarballLimitsActualFileSize(t *testing.T) {
	big := strings.Repeat("a", maxTopicFile+10)
	topics := makeTopicsTar(t, map[string]string{
		"explore-ref/topics/big/index.md": "no front matter\n" + big,
	})
	got, warnings, err := parseTopicsTarball(topics)
	if err != nil {
		t.Fatalf("parseTopicsTarball: %v", err)
	}
	if len(got) != 0 || len(warnings) == 0 {
		t.Fatalf("expected oversized topic skipped, got=%d warnings=%v", len(got), warnings)
	}
}

func TestNormalizeWarnsOnAliasConflict(t *testing.T) {
	tax := []byte(`{"taxonomy_version":"v","technologies":[
		{"canonical_id":"tech_a","name":"Alpha","aliases":["shared"]},
		{"canonical_id":"tech_b","name":"Beta","aliases":["shared"]}
	]}`)
	_, _, _, warnings, err := Normalize(tax, makeTopicsTar(t, nil), "fallback", "ref")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, w := range warnings {
		if strings.Contains(w, "alias") && strings.Contains(w, "shared") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected alias conflict warning, got %v", warnings)
	}
}
