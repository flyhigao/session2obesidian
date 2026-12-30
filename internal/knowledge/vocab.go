package knowledge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/model"
)

type Vocab struct {
	Version   int        `yaml:"version" json:"version"`
	Concepts  []Concept  `yaml:"concepts" json:"concepts"`
	Relations []Relation `yaml:"relations,omitempty" json:"relations,omitempty"`
}

// Relation declares a typed relationship between two concept categories. The
// approved vocabulary (JSON) is the only source of relation type definitions;
// no scripts or per-session relation types are accepted.
type Relation struct {
	ID               string `yaml:"id" json:"id"`
	Name             string `yaml:"name" json:"name"`
	SourceType       string `yaml:"source_type" json:"source_type"`
	TargetType       string `yaml:"target_type" json:"target_type"`
	Cardinality      string `yaml:"cardinality" json:"cardinality"` // one | many
	EvidenceRequired bool   `yaml:"evidence_required,omitempty" json:"evidence_required,omitempty"`
	Projection       string `yaml:"projection,omitempty" json:"projection,omitempty"`
}

// RelationMatch is a deterministic relation instance derived from concept
// evidence in one session.
type RelationMatch struct {
	Relation Relation
	Source   Concept
	Target   Concept
	Evidence []string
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
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		// Approved JSON vocabularies are strict: unknown fields indicate an
		// incompatible newer schema and must stop writes rather than be guessed.
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v); err != nil {
			return nil, nil, "", fmt.Errorf("parse approved json vocab: %w", err)
		}
		var extra any
		if err := dec.Decode(&extra); err == nil {
			return nil, nil, "", fmt.Errorf("parse approved json vocab: trailing data")
		}
	} else if err := yaml.Unmarshal(b, &v); err != nil {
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
		if err := validateVocabText("name", c.Name, 80, false); err != nil {
			return fmt.Errorf("vocab: concept %q: %w", c.ID, err)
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
		if err := validateVocabText("target", c.Target, 300, true); err != nil {
			return fmt.Errorf("vocab: concept %q: %w", c.ID, err)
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
		if c.Tag != "" {
			if err := validateVocabText("tag", c.Tag, 160, true); err != nil {
				return fmt.Errorf("vocab: concept %q: %w", c.ID, err)
			}
		}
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
			if err := validateVocabText("alias", a, 80, false); err != nil {
				return fmt.Errorf("vocab: concept %q: %w", c.ID, err)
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
	relIDs := map[string]bool{}
	projections := map[string]bool{}
	validType := func(t string) bool { return t == "technology" || t == "topic" }
	for i := range v.Relations {
		r := &v.Relations[i]
		r.ID = strings.TrimSpace(r.ID)
		r.Name = strings.TrimSpace(r.Name)
		r.SourceType = strings.ToLower(strings.TrimSpace(r.SourceType))
		r.TargetType = strings.ToLower(strings.TrimSpace(r.TargetType))
		r.Cardinality = strings.ToLower(strings.TrimSpace(r.Cardinality))
		r.Projection = strings.TrimSpace(r.Projection)
		if r.ID == "" || r.Name == "" {
			return fmt.Errorf("vocab: relations[%d] needs id and name", i)
		}
		if relIDs[r.ID] {
			return fmt.Errorf("vocab: duplicate relation id %q", r.ID)
		}
		relIDs[r.ID] = true
		if !validType(r.SourceType) || !validType(r.TargetType) {
			return fmt.Errorf("vocab: relation %q source_type/target_type must be technology or topic", r.ID)
		}
		if r.Cardinality != "one" && r.Cardinality != "many" {
			return fmt.Errorf("vocab: relation %q cardinality must be one or many", r.ID)
		}
		if r.Projection != "" {
			if !projectionRE.MatchString(r.Projection) {
				return fmt.Errorf("vocab: relation %q projection must be a simple field name", r.ID)
			}
			if reservedProjectionKeys[r.Projection] {
				return fmt.Errorf("vocab: relation %q projection %q conflicts with a reserved frontmatter field", r.ID, r.Projection)
			}
			if projections[r.Projection] {
				return fmt.Errorf("vocab: duplicate relation projection %q", r.Projection)
			}
			projections[r.Projection] = true
		}
	}
	return nil
}

func validateVocabText(kind, s string, maxRunes int, rejectWikiChars bool) error {
	if strings.ContainsAny(s, "\r\n\x00") {
		return fmt.Errorf("%s contains control/newline characters", kind)
	}
	if utf8.RuneCountInString(s) > maxRunes {
		return fmt.Errorf("%s exceeds %d characters", kind, maxRunes)
	}
	if rejectWikiChars && strings.ContainsAny(s, "|[]{}") {
		return fmt.Errorf("%s contains wikilink/YAML structural characters", kind)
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
	{"data-sync", "数据同步", "topic", nil},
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

// NewCandidateConcept validates a model-proposed concept before any human
// approval. Targets are deterministic and restricted to the approved vault
// prefixes; a supplied target must match the local canonical target.
func NewCandidateConcept(id, name, category, target string) (Concept, error) {
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	category = strings.ToLower(strings.TrimSpace(category))
	target = strings.TrimSpace(target)
	if id == "" || len(id) > 64 || !conceptIDRe.MatchString(id) {
		return Concept{}, fmt.Errorf("invalid concept id")
	}
	if name == "" || len([]rune(name)) > 80 || strings.ContainsAny(name, "\r\n\x00") {
		return Concept{}, fmt.Errorf("invalid concept name")
	}
	if category != "technology" && category != "topic" {
		return Concept{}, fmt.Errorf("invalid concept category")
	}
	c := newConcept(id, name, category, nil)
	if target != "" {
		if !strings.HasSuffix(strings.ToLower(target), ".md") {
			target += ".md"
		}
		if strings.Contains(target, "\\") || strings.HasPrefix(target, "/") || strings.Contains("/"+target+"/", "/../") || target != c.Target {
			return Concept{}, fmt.Errorf("concept target is outside the approved namespace")
		}
	}
	return c, nil
}

// MentionsConcept reports whether a message's prose mentions the concept name
// or one of its aliases. Fenced/inline code, block quotes, and negated
// occurrences are excluded so examples and negative statements do not count
// as evidence.
func MentionsConcept(m model.Message, c Concept) bool {
	prose := strings.ToLower(stripNonProse(m.Text))
	for _, alias := range append([]string{c.Name}, c.Aliases...) {
		if matchAlias(prose, strings.ToLower(strings.TrimSpace(alias))) {
			return true
		}
	}
	return false
}

var conceptIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func (v *Vocab) WriteYAML(path string) error {
	b, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".s2o-vocab-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	committed = true
	return nil
}

var projectionRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var reservedProjectionKeys = map[string]bool{
	"type": true, "agent": true, "session_id": true, "project": true,
	"tech_stack": true, "topics": true, "date": true, "started_at": true,
	"ended_at": true, "source_path": true, "parent_session": true,
	"tags": true, "s2o_schema": true,
}

// DetectRelations projects approved relations only when both source and target
// concept evidence occur in the same message. Evidence is deduplicated in
// message encounter order.
func DetectRelations(msgs []model.Message, v *Vocab, matches []Match) []RelationMatch {
	if v == nil || len(v.Relations) == 0 {
		return nil
	}
	byConcept := map[string]Match{}
	for _, m := range matches {
		byConcept[m.Concept.ID] = m
	}
	var out []RelationMatch
	for _, r := range v.Relations {
		for _, src := range v.Concepts {
			if src.Category != r.SourceType {
				continue
			}
			sm, ok := byConcept[src.ID]
			if !ok {
				continue
			}
			srcSet := map[string]bool{}
			for _, id := range sm.Evidence {
				srcSet[id] = true
			}
			for _, dst := range v.Concepts {
				if dst.Category != r.TargetType || dst.ID == src.ID {
					continue
				}
				dm, ok := byConcept[dst.ID]
				if !ok {
					continue
				}
				dstSet := map[string]bool{}
				for _, id := range dm.Evidence {
					dstSet[id] = true
				}
				var ev []string
				for _, m := range msgs {
					if srcSet[m.ID] && dstSet[m.ID] {
						ev = append(ev, m.ID)
					}
				}
				if len(ev) == 0 {
					continue
				}
				out = append(out, RelationMatch{Relation: r, Source: src, Target: dst, Evidence: ev})
			}
		}
	}
	return out
}

// Detect finds vocabulary concepts in message prose (code/quotes/negation removed).
// Matches are ordered by first evidence message.
func Detect(msgs []model.Message, v *Vocab) []Match {
	if v == nil || len(v.Concepts) == 0 {
		return nil
	}
	seenEvidence := map[string]map[string]bool{}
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
		prose := strings.ToLower(stripNonProse(m.Text))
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
			// One evidence reference per message, regardless of message order.
			if seenEvidence[mt.concept.ID] == nil {
				seenEvidence[mt.concept.ID] = map[string]bool{}
			}
			if !seenEvidence[mt.concept.ID][m.ID] {
				seenEvidence[mt.concept.ID][m.ID] = true
				matches[idx].Evidence = append(matches[idx].Evidence, m.ID)
			}
		}
	}
	return matches
}

var asciiAliasRe = regexp.MustCompile(`^[a-z0-9 _\-\.\+]+$`)

var aliasRegexCache sync.Map

func compiledAliasRegex(aliasLower string) *regexp.Regexp {
	if v, ok := aliasRegexCache.Load(aliasLower); ok {
		return v.(*regexp.Regexp)
	}
	re := regexp.MustCompile(`(^|[^a-z0-9_])` + regexp.QuoteMeta(aliasLower) + `([^a-z0-9_]|$)`)
	actual, _ := aliasRegexCache.LoadOrStore(aliasLower, re)
	return actual.(*regexp.Regexp)
}

func matchAlias(proseLower, aliasLower string) bool {
	if aliasLower == "" {
		return false
	}
	if asciiAliasRe.MatchString(aliasLower) {
		re := compiledAliasRegex(aliasLower)
		locs := re.FindAllStringSubmatchIndex(proseLower, -1)
		for _, loc := range locs {
			if len(loc) < 6 || loc[3] < 0 || loc[4] < 0 {
				continue
			}
			if !isNegatedOccurrence(proseLower, loc[3], loc[4]) {
				return true
			}
		}
		return false
	}
	for offset := 0; offset < len(proseLower); {
		idx := strings.Index(proseLower[offset:], aliasLower)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(aliasLower)
		if !isNegatedOccurrence(proseLower, start, end) {
			return true
		}
		_, size := utf8.DecodeRuneInString(proseLower[start:])
		if size < 1 {
			size = 1
		}
		offset = start + size
	}
	return false
}

var (
	inlineCodeRe                = regexp.MustCompile("`[^`\\n]*`")
	englishNegationPrefixRe     = regexp.MustCompile(`\b(not|no|never|without|avoid|avoiding|skip|skipping|instead of|rather than|don't|doesn't|didn't|isn't|aren't|won't|can't|cannot)\b`)
	englishNegationSuffixRe     = regexp.MustCompile(`\b(not used|not needed|no longer|deprecated|removed|disabled|obsolete|unused|is not|are not|was not|were not)\b`)
	chineseNegationPrefixTokens = []string{"不使用", "不用", "不要", "未用", "未使用", "没有使用", "没使用", "没有", "不含", "不包括", "不是", "并非", "不再", "避免", "禁用", "排除", "弃用", "不采用", "不选择", "不推荐", "不支持", "而不是", "拒绝"}
	chineseNegationSuffixTokens = []string{"不再使用", "不再", "不使用", "不用", "已弃用", "弃用", "已移除", "被禁用", "禁用", "废弃", "过时", "被替代", "替代了", "不是", "未使用"}
)

func isNegatedOccurrence(text string, startByte, endByte int) bool {
	if startByte < 0 || endByte < startByte || endByte > len(text) {
		return false
	}
	runes := []rune(text)
	start := utf8.RuneCountInString(text[:startByte])
	end := utf8.RuneCountInString(text[:endByte])
	isBoundary := func(r rune) bool {
		switch r {
		case '.', '!', '?', ';', ',', '\n', '。', '！', '？', '；', '，':
			return true
		}
		return false
	}
	prefixStart := start
	for i := start - 1; i >= 0 && start-prefixStart < 40; i-- {
		if isBoundary(runes[i]) {
			break
		}
		prefixStart = i
	}
	suffixEnd := end
	for i := end; i < len(runes) && suffixEnd-end < 24; i++ {
		if isBoundary(runes[i]) {
			break
		}
		suffixEnd = i + 1
	}
	prefix := string(runes[prefixStart:start])
	suffix := string(runes[end:suffixEnd])
	prefix = strings.ReplaceAll(prefix, "not only", " ")
	suffix = strings.ReplaceAll(suffix, "not only", " ")
	if englishNegationPrefixRe.MatchString(prefix) || englishNegationSuffixRe.MatchString(suffix) {
		return true
	}
	for _, tok := range chineseNegationPrefixTokens {
		if strings.Contains(prefix, tok) {
			return true
		}
	}
	for _, tok := range chineseNegationSuffixTokens {
		if strings.Contains(suffix, tok) {
			return true
		}
	}
	return false
}

// stripNonProse removes fenced code blocks, inline code spans, and blockquote
// examples before vocabulary matching.
func stripNonProse(s string) string {
	s = stripFencedCode(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), ">") {
			out = append(out, "")
			continue
		}
		out = append(out, line)
	}
	return inlineCodeRe.ReplaceAllString(strings.Join(out, "\n"), " ")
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
