// Package taxonomy downloads and normalizes the external technology and
// GitHub topic libraries used by semantic session tagging.
package taxonomy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/store"
)

const (
	maxTaxonomyBytes          = 32 << 20
	maxTopicsTarball          = 128 << 20
	maxTopicDecompressed      = 128 << 20
	maxTopicFile              = 1 << 20
	maxTopicFiles             = 5000
	maxTopicTotalDecompressed = 64 << 20
)

// Options controls one taxonomy synchronization.
type Options struct {
	TechTaxonomyURL     string
	TechTaxonomyRelease string
	GitHubExploreURL    string
	GitHubExploreRef    string
	Client              *http.Client
	Now                 func() time.Time
}

// Result is a normalized, deduplicated taxonomy snapshot.
type Result struct {
	Entries         []store.TechTaxonomyEntry
	Version         string
	Counts          map[string]int
	TaxonomyVersion string
	TaxonomySHA256  string
	ExploreSHA256   string
	Warnings        []string
	DownloadedAt    string
}

type taxonomyFile struct {
	TaxonomyVersion string `json:"taxonomy_version"`
	Technologies    []struct {
		CanonicalID string   `json:"canonical_id"`
		Name        string   `json:"name"`
		Slug        string   `json:"slug"`
		Description string   `json:"description"`
		Popularity  string   `json:"popularity"`
		Lifecycle   string   `json:"lifecycle"`
		UpdatedAt   string   `json:"updated_at"`
		Aliases     []string `json:"aliases"`
	} `json:"technologies"`
}

type stringList []string

func (s *stringList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		for _, part := range strings.Split(node.Value, ",") {
			if v := strings.TrimSpace(part); v != "" {
				*s = append(*s, v)
			}
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			if v := strings.TrimSpace(child.Value); v != "" {
				*s = append(*s, v)
			}
		}
	default:
		return fmt.Errorf("unsupported aliases node kind %d", node.Kind)
	}
	return nil
}

type topicFrontMatter struct {
	Topic            string     `yaml:"topic"`
	DisplayName      string     `yaml:"display_name"`
	ShortDescription string     `yaml:"short_description"`
	Aliases          stringList `yaml:"aliases"`
}

// Sync downloads both external sources and returns a deterministic snapshot.
// Entries are sorted by source, name and canonical_id.
func Sync(ctx context.Context, opts Options) (Result, error) {
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: 90 * time.Second}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if strings.TrimSpace(opts.TechTaxonomyURL) == "" {
		return Result{}, errors.New("taxonomy: tech taxonomy URL is required")
	}
	if strings.TrimSpace(opts.GitHubExploreURL) == "" {
		return Result{}, errors.New("taxonomy: GitHub explore URL is required")
	}
	taxBytes, err := fetchBytes(ctx, opts.Client, opts.TechTaxonomyURL, maxTaxonomyBytes)
	if err != nil {
		return Result{}, fmt.Errorf("fetch tech taxonomy: %w", err)
	}
	topicsBytes, err := fetchBytes(ctx, opts.Client, opts.GitHubExploreURL, maxTopicsTarball)
	if err != nil {
		return Result{}, fmt.Errorf("fetch GitHub topics: %w", err)
	}
	entries, taxVersion, counts, warnings, err := Normalize(taxBytes, topicsBytes, opts.TechTaxonomyRelease, opts.GitHubExploreRef)
	if err != nil {
		return Result{}, err
	}
	hash := sha256.New()
	hash.Write(taxBytes)
	hash.Write(topicsBytes)
	sum := hex.EncodeToString(hash.Sum(nil))
	version := fmt.Sprintf("tech:%s+topics:%s+%s", taxVersion, shortRef(opts.GitHubExploreRef), sum[:12])
	return Result{
		Entries:         entries,
		Version:         version,
		Counts:          counts,
		TaxonomyVersion: taxVersion,
		TaxonomySHA256:  sha256Text(taxBytes),
		ExploreSHA256:   sha256Text(topicsBytes),
		Warnings:        warnings,
		DownloadedAt:    opts.Now().UTC().Format(time.RFC3339),
	}, nil
}

func shortRef(ref string) string {
	if len(ref) > 8 {
		return ref[:8]
	}
	return ref
}

func sha256Text(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fetchBytes(ctx context.Context, client *http.Client, url string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "s2o-server")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	limited := io.LimitReader(resp.Body, maxBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxBytes)
	}
	return data, nil
}

// Normalize parses downloaded source bytes into deduplicated store entries.
func Normalize(taxBytes, topicsBytes []byte, fallbackRelease, fallbackRef string) ([]store.TechTaxonomyEntry, string, map[string]int, []string, error) {
	var tf taxonomyFile
	if err := json.Unmarshal(taxBytes, &tf); err != nil {
		return nil, "", nil, nil, fmt.Errorf("parse tech taxonomy JSON: %w", err)
	}
	if len(tf.Technologies) == 0 {
		return nil, "", nil, nil, errors.New("tech taxonomy contains no technologies")
	}
	taxVersion := strings.TrimSpace(tf.TaxonomyVersion)
	if taxVersion == "" {
		taxVersion = strings.TrimSpace(fallbackRelease)
	}
	entries := make([]store.TechTaxonomyEntry, 0, len(tf.Technologies)+1287)
	byCanonical := map[string]int{}
	aliasOwner := map[string]int{}
	var warnings []string
	warnedAlias := map[string]bool{}
	warnAliasConflict := func(key, owner, incoming string) {
		if key == "" || owner == incoming || warnedAlias[key] {
			return
		}
		warnedAlias[key] = true
		warnings = append(warnings, fmt.Sprintf("alias %q already belongs to %s; ignoring duplicate from %s", key, owner, incoming))
	}

	addTaxonomy := func(e store.TechTaxonomyEntry) {
		e.Source = "technology-taxonomy"
		e.Category = "technology"
		e.SourceID = strings.TrimSpace(e.SourceID)
		e.Name = strings.TrimSpace(e.Name)
		e.DisplayName = strings.TrimSpace(e.DisplayName)
		if e.DisplayName == "" {
			e.DisplayName = e.Name
		}
		e.Tag = technologyTag(e.Name)
		e.Aliases = uniqueStrings(append([]string{e.Name}, e.Aliases...))
		e.UpdatedAt = strings.TrimSpace(e.UpdatedAt)
		if e.CanonicalID == "" || e.Name == "" {
			return
		}
		if _, exists := byCanonical[e.CanonicalID]; exists {
			return
		}
		idx := len(entries)
		entries = append(entries, e)
		byCanonical[e.CanonicalID] = idx
		for _, alias := range e.Aliases {
			if key := normalizeKey(alias); key != "" {
				if owner, ok := aliasOwner[key]; !ok {
					aliasOwner[key] = idx
				} else {
					warnAliasConflict(key, entries[owner].CanonicalID, e.CanonicalID)
				}
			}
		}
	}
	for _, t := range tf.Technologies {
		addTaxonomy(store.TechTaxonomyEntry{
			CanonicalID: strings.TrimSpace(t.CanonicalID),
			SourceID:    strings.TrimSpace(t.Slug),
			Name:        t.Name,
			DisplayName: t.Name,
			Description: strings.TrimSpace(t.Description),
			Aliases:     t.Aliases,
			Lifecycle:   strings.TrimSpace(t.Lifecycle),
			Popularity:  strings.TrimSpace(t.Popularity),
			UpdatedAt:   strings.TrimSpace(t.UpdatedAt),
		})
	}
	if len(entries) == 0 {
		return nil, "", nil, nil, errors.New("tech taxonomy contains no usable entries")
	}

	topics, parseWarnings, err := parseTopicsTarball(topicsBytes)
	if err != nil {
		return nil, "", nil, nil, err
	}
	warnings = append(warnings, parseWarnings...)
	topicsFetched := len(topics)
	topicsAdded := 0
	topicsMerged := 0
	for _, topic := range topics {
		if topic.topic == "" {
			continue
		}
		var ownerIdx = -1
		for _, alias := range append([]string{topic.topic, topic.displayName}, topic.aliases...) {
			if idx, ok := aliasOwner[normalizeKey(alias)]; ok {
				ownerIdx = idx
				break
			}
		}
		if ownerIdx >= 0 {
			existing := &entries[ownerIdx]
			merged := false
			for _, alias := range append([]string{topic.topic, topic.displayName}, topic.aliases...) {
				if alias == "" {
					continue
				}
				if !containsFold(existing.Aliases, alias) {
					existing.Aliases = append(existing.Aliases, alias)
					merged = true
				}
				key := normalizeKey(alias)
				if _, ok := aliasOwner[key]; !ok && key != "" {
					aliasOwner[key] = ownerIdx
				}
			}
			if merged {
				topicsMerged++
			}
			continue
		}
		display := strings.TrimSpace(topic.displayName)
		if display == "" {
			display = topic.topic
		}
		aliases := uniqueStrings(append([]string{topic.topic, display}, topic.aliases...))
		e := store.TechTaxonomyEntry{
			CanonicalID: "gh_topic:" + topic.topic,
			Source:      "github-explore",
			SourceID:    topic.topic,
			Name:        display,
			DisplayName: display,
			Description: strings.TrimSpace(topic.description),
			Category:    "topic",
			Aliases:     aliases,
			Tag:         topicTag(display, topic.topic),
		}
		idx := len(entries)
		entries = append(entries, e)
		byCanonical[e.CanonicalID] = idx
		for _, alias := range aliases {
			if key := normalizeKey(alias); key != "" {
				if owner, ok := aliasOwner[key]; !ok {
					aliasOwner[key] = idx
				} else {
					warnAliasConflict(key, entries[owner].CanonicalID, e.CanonicalID)
				}
			}
		}
		topicsAdded++
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Source != entries[j].Source {
			return entries[i].Source < entries[j].Source
		}
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		return entries[i].CanonicalID < entries[j].CanonicalID
	})
	assignUniqueTags(entries)
	counts := map[string]int{
		"taxonomy_technologies": len(tf.Technologies),
		"github_topics":         topicsFetched,
		"github_topics_added":   topicsAdded,
		"github_topics_merged":  topicsMerged,
		"stored_entries":        len(entries),
	}
	return entries, taxVersion, counts, warnings, nil
}

type parsedTopic struct {
	topic       string
	displayName string
	description string
	aliases     []string
}

func parseTopicsTarball(data []byte) ([]parsedTopic, []string, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, nil, fmt.Errorf("open GitHub topics tarball: %w", err)
	}
	defer gz.Close()
	gzLimited := &io.LimitedReader{R: gz, N: maxTopicDecompressed + 1}
	tr := tar.NewReader(gzLimited)
	var topics []parsedTopic
	var warnings []string
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read GitHub topics tarball: %w", err)
		}
		if len(topics) >= maxTopicFiles {
			warnings = append(warnings, "topic tarball entry limit reached; remaining topics skipped")
			break
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		clean := filepath.ToSlash(filepath.Clean(hdr.Name))
		parts := strings.Split(clean, "/")
		var topic string
		found := false
		for i := 0; i+2 < len(parts); i++ {
			if parts[i] == "topics" && parts[i+2] == "index.md" {
				topic = parts[i+1]
				found = true
				break
			}
		}
		if !found || topic == "" {
			continue
		}
		if hdr.Size > maxTopicFile {
			warnings = append(warnings, fmt.Sprintf("skip topic %s: header size %d exceeds %d bytes", topic, hdr.Size, maxTopicFile))
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxTopicFile+1))
		if err != nil {
			return nil, nil, fmt.Errorf("read topic %s: %w", topic, err)
		}
		if len(data) > maxTopicFile {
			warnings = append(warnings, fmt.Sprintf("skip topic %s: file exceeds %d bytes", topic, maxTopicFile))
			continue
		}
		totalBytes += int64(len(data))
		if totalBytes > maxTopicTotalDecompressed {
			return nil, nil, fmt.Errorf("topic tarball decompressed data exceeds %d bytes", maxTopicTotalDecompressed)
		}
		front, body, err := splitTopicFile(data)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skip topic %s: %v", topic, err))
			continue
		}
		var meta topicFrontMatter
		if len(front) > 0 {
			if err := yaml.Unmarshal(front, &meta); err != nil {
				warnings = append(warnings, fmt.Sprintf("skip topic %s front matter: %v", topic, err))
				continue
			}
		}
		if strings.TrimSpace(meta.Topic) == "" {
			meta.Topic = topic
		}
		desc := strings.TrimSpace(meta.ShortDescription)
		if desc == "" {
			desc = firstBodyLine(body)
		}
		topics = append(topics, parsedTopic{
			topic:       strings.TrimSpace(meta.Topic),
			displayName: strings.TrimSpace(meta.DisplayName),
			description: desc,
			aliases:     []string(meta.Aliases),
		})
	}
	if gzLimited.N <= 0 {
		return nil, nil, fmt.Errorf("topic tarball decompressed stream exceeds %d bytes", maxTopicDecompressed)
	}
	sort.Slice(topics, func(i, j int) bool { return topics[i].topic < topics[j].topic })
	return topics, warnings, nil
}

func splitTopicFile(data []byte) ([]byte, string, error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil, strings.TrimSpace(text), nil
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return []byte(strings.Join(lines[1:i], "\n")), strings.TrimSpace(strings.Join(lines[i+1:], "\n")), nil
		}
	}
	return nil, "", errors.New("unterminated front matter")
}

func firstBodyLine(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line != "" {
			if r := []rune(line); len(r) > 300 {
				line = string(r[:300])
			}
			return line
		}
	}
	return ""
}

var specialTagNames = map[string]string{
	"c#":          "csharp",
	"c++":         "cpp",
	".net":        "dotnet",
	"f#":          "fsharp",
	"asp.net":     "aspnet",
	"node.js":     "nodejs",
	"objective-c": "objective-c",
	"javascript":  "javascript",
}

func technologyTag(name string) string {
	return "技术/" + tagPart(name)
}

func topicTag(displayName, topic string) string {
	if strings.TrimSpace(displayName) == "" {
		displayName = topic
	}
	return "主题/" + tagPart(displayName)
}

func tagPart(name string) string {
	if v, ok := specialTagNames[strings.ToLower(strings.TrimSpace(name))]; ok {
		return v
	}
	part := knowledge.SanitizeTagPart(name)
	part = strings.ReplaceAll(part, ".", "-")
	part = strings.ReplaceAll(part, "+", "-")
	part = strings.Trim(part, "-")
	if part == "" {
		return "concept"
	}
	return part
}

// NormalizeKey exposes the canonical name matching key used by the taxonomy
// resolver so other packages use identical comparisons.
func NormalizeKey(s string) string {
	return normalizeKey(s)
}

// ExtensionEntry builds a deterministic model-created entry for a niche term
// absent from the downloaded taxonomy/topics library. The returned canonical
// id is stable for the same name and kind, so repeated runs reuse the entry.
func ExtensionEntry(name, kind string) store.TechTaxonomyEntry {
	name = strings.Join(strings.Fields(strings.TrimSpace(name)), " ")
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind != "topic" {
		kind = "technology"
	}
	key := normalizeKey(name)
	if key == "" {
		key = "concept"
	}
	sum := sha256Text([]byte(kind + "\x00" + key))
	short := sum[:12]
	entry := store.TechTaxonomyEntry{
		Name:        name,
		DisplayName: name,
		Description: "model-extracted extension entry",
		Category:    kind,
		Aliases:     []string{},
		Popularity:  "Rare",
		Source:      "model-extension",
		SourceID:    key,
	}
	if kind == "topic" {
		entry.CanonicalID = "ext:topic:" + short
		entry.Tag = topicTag(name, name)
	} else {
		entry.CanonicalID = "ext:tech:" + short
		entry.Tag = technologyTag(name)
	}
	return entry
}

func normalizeKey(s string) string {
	raw := strings.ToLower(strings.TrimSpace(s))
	raw = strings.Join(strings.Fields(raw), " ")
	switch raw {
	case "c#", "c sharp", "csharp":
		return "csharp"
	case "c++", "cpp":
		return "cpp"
	case ".net", "dotnet":
		return "dotnet"
	case "f#", "f sharp", "fsharp":
		return "fsharp"
	case "asp.net", "aspnet":
		return "aspnet"
	case "node.js", "nodejs":
		return "nodejs"
	case "objective-c", "objective c", "objectivec":
		return "objectivec"
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r > 0x7f:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func containsFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func uniqueStrings(list []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(list))
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func assignUniqueTags(entries []store.TechTaxonomyEntry) {
	groups := map[string][]int{}
	for i := range entries {
		groups[entries[i].Tag] = append(groups[entries[i].Tag], i)
	}
	for tag, idxs := range groups {
		if len(idxs) < 2 {
			continue
		}
		for _, idx := range idxs {
			sum := sha256.Sum256([]byte(entries[idx].CanonicalID))
			entries[idx].Tag = tag + "-" + hex.EncodeToString(sum[:3])
		}
	}
}
