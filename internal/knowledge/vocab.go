package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/model"
)

type Vocab struct {
	Version  int       `yaml:"version" json:"version"`
	Concepts []Concept `yaml:"concepts" json:"concepts"`
}

type Concept struct {
	ID       string   `yaml:"id" json:"id"`
	Name     string   `yaml:"name" json:"name"`
	Category string   `yaml:"category" json:"category"` // technology | topic
	Target   string   `yaml:"target" json:"target"`
	Tag      string   `yaml:"tag" json:"tag"`
	Aliases  []string `yaml:"aliases,omitempty" json:"aliases,omitempty"`
}

type Match struct {
	Concept  Concept
	Evidence []string // message IDs in encounter order
}

func Load(path string) (*Vocab, []byte, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, "", err
	}
	var v Vocab
	if err := yaml.Unmarshal(b, &v); err != nil {
		return nil, nil, "", fmt.Errorf("parse vocab: %w", err)
	}
	if err := v.Validate(); err != nil {
		return nil, nil, "", err
	}
	sum := sha256.Sum256(b)
	return &v, b, hex.EncodeToString(sum[:]), nil
}

func (v *Vocab) Validate() error {
	if v.Version < 1 {
		return fmt.Errorf("vocab: version must be >= 1")
	}
	if len(v.Concepts) == 0 {
		return fmt.Errorf("vocab: at least one concept is required")
	}
	ids := map[string]bool{}
	tags := map[string]bool{}
	targets := map[string]bool{}
	for i := range v.Concepts {
		c := &v.Concepts[i]
		c.ID = strings.TrimSpace(c.ID)
		c.Name = strings.TrimSpace(c.Name)
		c.Category = strings.ToLower(strings.TrimSpace(c.Category))
		c.Target = strings.TrimSpace(c.Target)
		c.Tag = strings.TrimSpace(c.Tag)
		if c.ID == "" || c.Name == "" {
			return fmt.Errorf("vocab: concepts[%d] needs id and name", i)
		}
		if c.Category != "technology" && c.Category != "topic" {
			return fmt.Errorf("vocab: concept %q category must be technology or topic", c.ID)
		}
		if ids[c.ID] {
			return fmt.Errorf("vocab: duplicate concept id %q", c.ID)
		}
		ids[c.ID] = true
		if c.Target == "" || strings.Contains(c.Target, "\\") || strings.HasPrefix(c.Target, "/") {
			return fmt.Errorf("vocab: concept %q target must be a relative vault path", c.ID)
		}
		if !strings.HasSuffix(strings.ToLower(c.Target), ".md") {
			c.Target += ".md"
		}
		if strings.Contains("/"+c.Target+"/", "/../") {
			return fmt.Errorf("vocab: concept %q target escapes the vault", c.ID)
		}
		if targets[c.Target] {
			return fmt.Errorf("vocab: duplicate concept target %q", c.Target)
		}
		targets[c.Target] = true
		if c.Tag == "" {
			prefix := "主题/"
			if c.Category == "technology" {
				prefix = "技术/"
			}
			c.Tag = prefix + SanitizeTagPart(c.Name)
		}
		if tags[c.Tag] {
			return fmt.Errorf("vocab: duplicate concept tag %q", c.Tag)
		}
		tags[c.Tag] = true
		// Normalize aliases, drop empties/duplicates equal to name.
		seen := map[string]bool{}
		var aliases []string
		for _, a := range c.Aliases {
			a = strings.TrimSpace(a)
			if a == "" || strings.EqualFold(a, c.Name) {
				continue
			}
			key := strings.ToLower(a)
			if seen[key] {
				continue
			}
			seen[key] = true
			aliases = append(aliases, a)
		}
		c.Aliases = aliases
	}
	return nil
}

var (
	tagUnsafeRe  = regexp.MustCompile(`[\\/#^|\[\]]+`)
	spacesRe     = regexp.MustCompile(`\s+`)
	fileUnsafeRe = regexp.MustCompile(`[\\/:*?"<>|#^\[\]]+`)
)

func SanitizeTagPart(s string) string {
	s = strings.TrimSpace(s)
	s = tagUnsafeRe.ReplaceAllString(s, "-")
	s = spacesRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "concept"
	}
	return s
}

func sanitizeName(s string) string {
	s = fileUnsafeRe.ReplaceAllString(strings.TrimSpace(s), "-")
	s = spacesRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "concept"
	}
	return s
}

func slugID(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	id := strings.Trim(b.String(), "-")
	if id == "" {
		sum := sha256.Sum256([]byte(name))
		id = "concept-" + hex.EncodeToString(sum[:4])
	}
	return id
}

type coreDef struct {
	id, name, category string
	aliases            []string
}

var coreDefs = []coreDef{
	{"git", "Git", "technology", []string{"git", "github"}},
	{"sqlite", "SQLite", "technology", []string{"sqlite", "sqlite3"}},
	{"go", "Go", "technology", []string{"golang"}},
	{"python", "Python", "technology", []string{"python3"}},
	{"docker", "Docker", "technology", nil},
	{"linux", "Linux", "technology", nil},
	{"obsidian", "Obsidian", "technology", nil},
	{"data-sync", "数据同步", "topic", []string{"同步", "sync"}},
	{"graph-database", "图数据库", "topic", []string{"graph database"}},
	{"neo4j", "Neo4j", "topic", []string{"neo4j"}},
	{"rag", "RAG", "topic", []string{"retrieval augmented generation"}},
	{"agent", "Agent", "topic", []string{"ai agent", "智能体"}},
}

func newConcept(id, name, category string, aliases []string) Concept {
	c := Concept{
		ID:       id,
		Name:     name,
		Category: category,
		Tag:      "主题/" + SanitizeTagPart(name),
		Aliases:  aliases,
	}
	if category == "technology" {
		c.Target = "04-Technologies/" + sanitizeName(name) + ".md"
		c.Tag = "技术/" + SanitizeTagPart(name)
	} else {
		c.Target = "05-Topics/" + sanitizeName(name) + ".md"
	}
	return c
}

// DefaultVocab builds a starter vocabulary from common concepts plus the
// user's declared technology stack.
func DefaultVocab(techStack []string) *Vocab {
	byID := map[string]Concept{}
	order := []string{}
	add := func(c Concept) {
		if _, ok := byID[c.ID]; ok {
			return
		}
		for _, existing := range byID {
			if existing.Tag == c.Tag {
				return
			}
		}
		byID[c.ID] = c
		order = append(order, c.ID)
	}
	for _, d := range coreDefs {
		add(newConcept(d.id, d.name, d.category, d.aliases))
	}
	for _, name := range techStack {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		id := slugID(name)
		c := newConcept(id, name, "technology", nil)
		add(c)
	}
	v := &Vocab{Version: 1}
	for _, id := range order {
		v.Concepts = append(v.Concepts, byID[id])
	}
	return v
}

func (v *Vocab) WriteYAML(path string) error {
	b, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// Detect finds vocabulary concepts in message prose (fenced code removed).
// Matches are ordered by first evidence message.
func Detect(msgs []model.Message, v *Vocab) []Match {
	type matcher struct {
		concept Concept
		aliases []string
	}
	matchers := make([]matcher, 0, len(v.Concepts))
	for _, c := range v.Concepts {
		aliases := append([]string{c.Name}, c.Aliases...)
		matchers = append(matchers, matcher{concept: c, aliases: aliases})
	}
	result := map[string]int{}
	var matches []Match
	for _, m := range msgs {
		prose := strings.ToLower(stripFencedCode(m.Text))
		for _, mt := range matchers {
			hit := false
			for _, alias := range mt.aliases {
				if matchAlias(prose, strings.ToLower(alias)) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			idx, ok := result[mt.concept.ID]
			if !ok {
				idx = len(matches)
				result[mt.concept.ID] = idx
				matches = append(matches, Match{Concept: mt.concept})
			}
			// One evidence reference per message.
			if ev := matches[idx].Evidence; len(ev) == 0 || ev[len(ev)-1] != m.ID {
				matches[idx].Evidence = append(matches[idx].Evidence, m.ID)
			}
		}
	}
	return matches
}

var asciiAliasRe = regexp.MustCompile(`^[a-z0-9 _\-\.\+]+$`)

func matchAlias(proseLower, aliasLower string) bool {
	if aliasLower == "" {
		return false
	}
	if asciiAliasRe.MatchString(aliasLower) {
		re := regexp.MustCompile(`(^|[^a-z0-9_])` + regexp.QuoteMeta(aliasLower) + `([^a-z0-9_]|$)`)
		return re.MatchString(proseLower)
	}
	return strings.Contains(proseLower, aliasLower)
}

func stripFencedCode(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	inFence := false
	fence := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inFence = true
				if strings.HasPrefix(trimmed, "~~~") {
					fence = "~~~"
				} else {
					fence = "```"
				}
				continue
			}
			out = append(out, line)
		} else if strings.HasPrefix(trimmed, fence) {
			inFence = false
		}
	}
	return strings.Join(out, "\n")
}

// Matches for sorted concept IDs (testing helper).
func SortedIDs(ms []Match) []string {
	ids := make([]string, 0, len(ms))
	for _, m := range ms {
		ids = append(ids, m.Concept.ID)
	}
	sort.Strings(ids)
	return ids
}
