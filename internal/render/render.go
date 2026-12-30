package render

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/flyhigao/session2obesidian/internal/config"
	"github.com/flyhigao/session2obesidian/internal/knowledge"
	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/flyhigao/session2obesidian/internal/source"
)

const SchemaVersion = 1

type RawNoteInput struct {
	Ref             model.SessionRef
	Project         config.Project
	Messages        []model.Message
	Matches         []knowledge.Match
	Tags            []string
	RedactionCounts map[string]int
	Location        *time.Location
	RawSessionsDir  string
	DeviceName      string
	ParentSession   string
	Management      *ManagementBlock
	// RawNotePath is the actual vault-relative raw note path. When set it is
	// used for internal anchor links so a later title change does not break
	// links in an existing note whose path stays stable.
	RawNotePath string
}

// reservedFrontmatterKeys cannot be overwritten by relation projections.
var reservedFrontmatterKeys = map[string]bool{
	"type": true, "agent": true, "session_id": true, "project": true,
	"tech_stack": true, "topics": true, "date": true, "started_at": true,
	"ended_at": true, "source_path": true, "parent_session": true,
	"tags": true, "s2o_schema": true,
}

type frontmatter struct {
	Type          string         `yaml:"type"`
	Agent         string         `yaml:"agent"`
	SessionID     string         `yaml:"session_id"`
	Project       string         `yaml:"project"`
	TechStack     []string       `yaml:"tech_stack,omitempty"`
	Topics        []string       `yaml:"topics,omitempty"`
	Date          string         `yaml:"date"`
	StartedAt     string         `yaml:"started_at"`
	EndedAt       string         `yaml:"ended_at,omitempty"`
	SourcePath    string         `yaml:"source_path"`
	ParentSession string         `yaml:"parent_session,omitempty"`
	Tags          []string       `yaml:"tags"`
	S2OSchema     int            `yaml:"s2o_schema"`
	Extra         map[string]any `yaml:",inline,omitempty"`
}

func frontmatterBlock(v any) (string, error) {
	b, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	return "---\n" + string(b) + "---\n", nil
}

func locOrUTC(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

func localDate(t time.Time, loc *time.Location) string {
	return t.In(locOrUTC(loc)).Format("2006-01-02")
}

func sanitizeFilename(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|', '\n', '\r', '\t':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), " .-")
	if out == "" {
		return "unknown"
	}
	return out
}

func SanitizeFilename(s string) string { return sanitizeFilename(s) }

// TitleSlug converts a session title into a readable, filesystem-safe slug.
// Unicode letters and digits are preserved (for example Chinese titles), while
// punctuation and whitespace collapse into single hyphens.
func TitleSlug(title string) string {
	var b strings.Builder
	prevSep := false
	count := 0
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if count >= 64 {
				break
			}
			if prevSep && b.Len() > 0 {
				b.WriteByte('-')
			}
			prevSep = false
			b.WriteRune(r)
			count++
		} else {
			prevSep = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "untitled"
	}
	return out
}

func sanitizedID(id string) string {
	s := strings.ToLower(strings.TrimSpace(id))
	s = strings.TrimPrefix(s, "session-")
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

func fallbackShortID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "session-" + hex.EncodeToString(sum[:4])
}

// ShortIDWithLimit returns a filename-safe session identifier, using at most
// limit characters of the sanitized source id.
func ShortIDWithLimit(id string, limit int) string {
	out := sanitizedID(id)
	if out == "" {
		return fallbackShortID(id)
	}
	r := []rune(out)
	if limit > 0 && len(r) > limit {
		r = r[:limit]
	}
	out = strings.Trim(string(r), "-")
	if out == "" {
		return fallbackShortID(id)
	}
	return out
}

// ShortID returns a compact filename-safe session identifier (first 8
// alphanumeric/hyphen characters of the source id).
func ShortID(id string) string {
	return ShortIDWithLimit(id, 8)
}

// ShortIDCandidates returns progressively longer, collision-resistant
// filename-safe identifiers for a source id. The first candidate is ShortID(id).
func ShortIDCandidates(id string) []string {
	full := sanitizedID(id)
	if full == "" {
		return []string{fallbackShortID(id)}
	}
	limits := []int{8, 12, 16, 20, 24, 32}
	seen := map[string]bool{}
	out := make([]string, 0, len(limits)+2)
	add := func(v string) {
		v = strings.Trim(v, "-")
		if v == "" {
			v = fallbackShortID(id)
		}
		if seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	for _, limit := range limits {
		add(ShortIDWithLimit(id, limit))
	}
	add(full)
	add(fallbackShortID(id))
	return out
}

// RawNoteRelPath returns the vault-relative path for a raw session note:
// <baseDir>/<device>/<cwd-slug>/<title-slug>-<YYYYMM>-<agent>-<short-id>.md
func RawNoteRelPath(ref model.SessionRef, deviceName string, loc *time.Location, fallback time.Time, baseDir string) string {
	return rawNoteRelPathWithID(ref, deviceName, loc, fallback, baseDir, ShortID(ref.SourceID))
}

func rawNoteRelPathWithID(ref model.SessionRef, deviceName string, loc *time.Location, fallback time.Time, baseDir, id string) string {
	started := ref.CreatedAt
	if started.IsZero() {
		started = fallback
	}
	if started.IsZero() {
		started = time.Unix(0, 0).UTC()
	}
	baseDir = strings.Trim(strings.TrimSpace(baseDir), "/")
	if baseDir == "" {
		baseDir = "raw-sessions"
	}
	month := started.In(locOrUTC(loc)).Format("200601")
	device := safePathComponent(strings.TrimSpace(deviceName))
	agent := safePathComponent(ref.Agent)
	cwdSlug := safePathComponent(source.SessionPathComponent(ref.Cwd))
	title := TitleSlug(ref.Title)
	return fmt.Sprintf("%s/%s/%s/%s-%s-%s-%s.md", baseDir, device, cwdSlug, title, month, agent, id)
}

// RawNoteRelPathCandidates returns raw note paths with progressively longer
// short IDs, all sharing the same device/cwd/title/month/agent path segments.
func RawNoteRelPathCandidates(ref model.SessionRef, deviceName string, loc *time.Location, fallback time.Time, baseDir string) []string {
	ids := ShortIDCandidates(ref.SourceID)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, rawNoteRelPathWithID(ref, deviceName, loc, fallback, baseDir, id))
	}
	return out
}

// ProjectNoteRelPath returns the vault-relative path for a project index note.
func ProjectNoteRelPath(p config.Project) string {
	note := strings.TrimSpace(p.ProjectNote)
	if note != "" {
		n := strings.TrimPrefix(strings.ReplaceAll(note, "\\", "/"), "/")
		n = path.Clean(n)
		if n != "." && n != ".." && !strings.HasPrefix(n, "../") && !strings.Contains(n, "/../") {
			if strings.HasSuffix(strings.ToLower(n), ".md") {
				return n
			}
			return n + ".md"
		}
	}
	return "02-Projects/" + sanitizeFilename(p.Name) + ".md"
}

func wikilink(pathWithoutExt, display string) string {
	target := sanitizeWikilinkTarget(pathWithoutExt)
	display = sanitizeInlineText(display)
	display = strings.ReplaceAll(display, "|", "-")
	display = strings.ReplaceAll(display, "]", ")")
	return "[[" + target + "|" + display + "]]"
}

func sanitizeWikilinkTarget(target string) string {
	base, fragment := target, ""
	if idx := strings.LastIndex(target, "#^"); idx >= 0 {
		base, fragment = target[:idx], target[idx:]
	}
	var b strings.Builder
	for _, r := range strings.TrimSpace(base) {
		switch r {
		case '\n', '\r', '\t', '|':
			b.WriteByte('-')
		case '[', ']', '#', '^':
			b.WriteByte('-')
		default:
			if r < 0x20 {
				continue
			}
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if fragment != "" {
		var fb strings.Builder
		for _, r := range fragment[2:] {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				fb.WriteRune(r)
			}
		}
		if fb.Len() > 0 {
			out += "#^" + fb.String()
		}
	}
	if out == "" {
		return "unknown"
	}
	return out
}

// sanitizeInlineText keeps generated/user text on one safe line for headings,
// list labels and link display text. Structural marker/HTML characters are
// neutralized so a session title cannot break the raw note structure.
func sanitizeInlineText(s string) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	s = EscapeManagementMarker(s)
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

func trimMD(path string) string {
	return strings.TrimSuffix(path, ".md")
}

func safePathComponent(s string) string {
	if s == "" {
		return "unknown"
	}
	if s == "." || s == ".." {
		var b strings.Builder
		for _, r := range s {
			fmt.Fprintf(&b, "~%06X", r)
		}
		return b.String()
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' || r == '~' {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "~%06X", r)
		}
	}
	raw := b.String()
	if len(raw) > 180 {
		sum := sha256.Sum256([]byte(s))
		return raw[:150] + "-" + hex.EncodeToString(sum[:8])
	}
	return raw
}

func MessageAnchor(messageID string) string {
	base := sanitizeAnchor(messageID)
	if len(base) > 64 {
		sum := sha256.Sum256([]byte(messageID))
		base = strings.Trim(base[:40], "-") + "-" + hex.EncodeToString(sum[:4])
	}
	return "s2o-" + base
}

func sanitizeAnchor(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "message"
	}
	return out
}

func anchorForMessage(m model.Message) string {
	if strings.TrimSpace(m.Anchor) != "" {
		return strings.TrimSpace(m.Anchor)
	}
	return MessageAnchor(m.ID)
}

// RenderRawNote renders a complete raw session Markdown note.
func RenderRawNote(in RawNoteInput) (string, error) {
	loc := locOrUTC(in.Location)
	started := in.Ref.CreatedAt
	if started.IsZero() && len(in.Messages) > 0 {
		started = in.Messages[0].Time
	}
	if started.IsZero() {
		started = time.Unix(0, 0).UTC()
	}
	ended := started
	for i := len(in.Messages) - 1; i >= 0; i-- {
		if !in.Messages[i].Time.IsZero() {
			ended = in.Messages[i].Time
			break
		}
	}
	title := strings.TrimSpace(in.Ref.Title)
	if title == "" {
		title = fmt.Sprintf("%s 会话 %s", in.Ref.Agent, started.In(loc).Format("2006-01-02 15:04"))
	}
	tags := make([]string, 0, len(in.Matches))
	if in.Tags != nil {
		tags = make([]string, 0, len(in.Tags))
		seenTags := map[string]bool{}
		for _, tag := range in.Tags {
			tag = strings.TrimSpace(tag)
			if tag == "" || seenTags[tag] {
				continue
			}
			seenTags[tag] = true
			tags = append(tags, tag)
		}
	}
	techStack := make([]string, 0, len(in.Matches))
	topics := make([]string, 0, len(in.Matches))
	seenTech := map[string]bool{}
	seenTopic := map[string]bool{}
	for _, m := range in.Matches {
		if in.Tags == nil {
			tags = append(tags, m.Concept.Tag)
		}
		if strings.TrimSpace(m.Concept.Target) == "" {
			continue
		}
		link := "[[" + trimMD(strings.TrimSpace(m.Concept.Target)) + "]]"
		switch m.Concept.Category {
		case "technology":
			if !seenTech[link] {
				seenTech[link] = true
				techStack = append(techStack, link)
			}
		case "topic":
			if !seenTopic[link] {
				seenTopic[link] = true
				topics = append(topics, link)
			}
		}
	}
	projectLink := ""
	if in.Project.Name != "" {
		projectLink = "[[" + trimMD(ProjectNoteRelPath(in.Project)) + "]]"
	}

	fm := frontmatter{
		Type:          "session",
		Agent:         in.Ref.Agent,
		SessionID:     in.Ref.SourceID,
		Project:       projectLink,
		TechStack:     techStack,
		Topics:        topics,
		Date:          localDate(started, loc),
		StartedAt:     started.In(loc).Format(time.RFC3339),
		EndedAt:       ended.In(loc).Format(time.RFC3339),
		SourcePath:    in.Ref.SourcePath,
		ParentSession: strings.TrimSpace(in.ParentSession),
		Tags:          tags,
		S2OSchema:     SchemaVersion,
	}
	if in.Management != nil && len(in.Management.Relations) > 0 {
		values := map[string][]string{}
		seen := map[string]map[string]bool{}
		var order []string
		for _, rel := range in.Management.Relations {
			projection := strings.TrimSpace(rel.Projection)
			if projection == "" || reservedFrontmatterKeys[projection] {
				continue
			}
			value := ""
			if target := strings.TrimSpace(rel.Target); target != "" {
				value = "[[" + trimMD(target) + "]]"
			} else {
				value = strings.TrimSpace(rel.TargetConcept)
			}
			if value == "" {
				continue
			}
			if _, ok := seen[projection]; !ok {
				seen[projection] = map[string]bool{}
				order = append(order, projection)
			}
			if seen[projection][value] {
				continue
			}
			seen[projection][value] = true
			values[projection] = append(values[projection], value)
		}
		if len(order) > 0 {
			fm.Extra = map[string]any{}
			for _, projection := range order {
				vals := values[projection]
				if len(vals) == 1 {
					fm.Extra[projection] = vals[0]
				} else {
					fm.Extra[projection] = vals
				}
			}
		}
	}
	head, err := frontmatterBlock(fm)
	if err != nil {
		return "", err
	}

	msgIndex := map[string]int{}
	anchorByID := map[string]string{}
	for i, m := range in.Messages {
		if _, ok := msgIndex[m.ID]; !ok {
			msgIndex[m.ID] = i + 1
			anchorByID[m.ID] = anchorForMessage(m)
		}
	}

	var b strings.Builder
	b.WriteString(head)
	b.WriteString("\n# " + sanitizeInlineText(title) + "\n\n")
	b.WriteString(fmt.Sprintf("- 时间: %s ~ %s\n", started.In(loc).Format(time.RFC3339), ended.In(loc).Format(time.RFC3339)))
	if in.Project.Name != "" {
		projectNote := trimMD(ProjectNoteRelPath(in.Project))
		b.WriteString(fmt.Sprintf("- 项目: %s\n", wikilink(projectNote, in.Project.Name)))
	}
	b.WriteString(fmt.Sprintf("- 原始会话: `%s`\n", in.Ref.SourcePath))
	if len(in.RedactionCounts) > 0 {
		b.WriteString("- 脱敏统计: " + formatCounts(in.RedactionCounts) + "\n")
	}
	b.WriteString("\n## 知识关联\n\n")
	if len(in.Matches) == 0 {
		b.WriteString("（未命中词汇表概念）\n")
	} else {
		rawPath := strings.TrimSpace(in.RawNotePath)
		if rawPath == "" {
			rawPath = RawNoteRelPath(in.Ref, in.DeviceName, loc, started, in.RawSessionsDir)
		}
		rawPathNoExt := trimMD(rawPath)
		for _, m := range in.Matches {
			b.WriteString(fmt.Sprintf("- %s", wikilink(trimMD(m.Concept.Target), m.Concept.Name)))
			var refs []string
			for _, id := range m.Evidence {
				if n, ok := msgIndex[id]; ok {
					anchor := anchorByID[id]
					if anchor == "" {
						anchor = MessageAnchor(id)
					}
					refs = append(refs, wikilink(fmt.Sprintf("%s#^%s", rawPathNoExt, anchor), fmt.Sprintf("消息 %d", n)))
				}
			}
			if len(refs) > 0 {
				b.WriteString(" — 证据: " + strings.Join(refs, "、"))
			}
			b.WriteString("\n")
		}
	}
	if in.Management != nil && len(in.Management.Relations) > 0 {
		b.WriteString("\n## 知识关系\n\n")
		for _, rel := range in.Management.Relations {
			name := rel.Name
			if name == "" {
				name = rel.RelationID
			}
			b.WriteString(fmt.Sprintf("- %s: %s → %s", sanitizeInlineText(name), sanitizeInlineText(rel.SourceConcept), sanitizeInlineText(rel.TargetConcept)))
			if rel.Target != "" {
				b.WriteString(" ([[" + sanitizeWikilinkTarget(trimMD(strings.TrimSpace(rel.Target))) + "]])")
			}
			var refs []string
			for _, id := range rel.Evidence {
				if n, ok := msgIndex[id]; ok {
					anchor := anchorByID[id]
					if anchor == "" {
						anchor = MessageAnchor(id)
					}
					if rawPath := strings.TrimSpace(in.RawNotePath); rawPath != "" {
						refs = append(refs, wikilink(fmt.Sprintf("%s#^%s", trimMD(rawPath), anchor), fmt.Sprintf("消息 %d", n)))
					} else {
						refs = append(refs, fmt.Sprintf("消息 %d", n))
					}
				}
			}
			if len(refs) > 0 {
				b.WriteString(" — 证据: " + strings.Join(refs, "、"))
			}
			b.WriteString("\n")
		}
	}
	b.WriteString("\n## 对话\n\n")
	for i, m := range in.Messages {
		clock := ""
		if !m.Time.IsZero() {
			clock = " · " + m.Time.In(loc).Format("15:04:05")
		}
		b.WriteString(fmt.Sprintf("### 消息 %d · %s%s\n\n", i+1, m.Role, clock))
		b.WriteString(RenderedText(m.Text))
		b.WriteString("\n^" + anchorForMessage(m) + "\n\n")
	}
	body := strings.TrimRight(b.String(), "\n") + "\n"
	if in.Management != nil {
		mb := *in.Management
		if strings.TrimSpace(mb.RawPath) == "" {
			if rp := strings.TrimSpace(in.RawNotePath); rp != "" {
				mb.RawPath = rp
			} else {
				mb.RawPath = RawNoteRelPath(in.Ref, in.DeviceName, loc, started, in.RawSessionsDir)
			}
		}
		out, err := EncodeManagementBlock(body, &mb)
		if err != nil {
			return "", err
		}
		return out, nil
	}
	return body, nil
}

func formatCounts(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	// simple deterministic sort without importing extra packages in caller paths
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, counts[k]))
	}
	return strings.Join(parts, ", ")
}

type ProjectSession struct {
	RelPath string
	Title   string
	Date    string
	Agent   string
}

type ProjectNoteInput struct {
	Project  config.Project
	Sessions []ProjectSession
	Concepts []knowledge.Concept
}

type projectFrontmatter struct {
	Type      string   `yaml:"type"`
	Project   string   `yaml:"project"`
	Path      string   `yaml:"path,omitempty"`
	Tags      []string `yaml:"tags"`
	S2OSchema int      `yaml:"s2o_schema"`
}

// RenderProjectNote renders a project index note with sessions and topics.
func RenderProjectNote(in ProjectNoteInput) (string, error) {
	fm := projectFrontmatter{
		Type:      "project",
		Project:   in.Project.Name,
		Path:      in.Project.Path,
		Tags:      []string{"项目"},
		S2OSchema: SchemaVersion,
	}
	head, err := frontmatterBlock(fm)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(head)
	b.WriteString("\n# " + sanitizeInlineText(in.Project.Name) + "\n\n")
	if in.Project.Path != "" {
		b.WriteString("- 路径: `" + sanitizeInlineText(in.Project.Path) + "`\n")
	}
	if in.Project.ProjectNote != "" {
		b.WriteString("- 说明页: `" + sanitizeInlineText(in.Project.ProjectNote) + "`\n")
	}
	b.WriteString("\n## 会话索引\n\n")
	if len(in.Sessions) == 0 {
		b.WriteString("（暂无会话）\n")
	} else {
		for _, s := range in.Sessions {
			title := sanitizeInlineText(s.Title)
			if title == "" {
				title = s.RelPath
			}
			b.WriteString(fmt.Sprintf("- %s %s (%s) — %s\n", sanitizeInlineText(s.Date), wikilink(trimMD(s.RelPath), title), sanitizeInlineText(s.Agent), "`"+sanitizeInlineText(s.RelPath)+"`"))
		}
	}
	b.WriteString("\n## 知识主题\n\n")
	if len(in.Concepts) == 0 {
		b.WriteString("（暂无知识主题）\n")
	} else {
		for _, c := range in.Concepts {
			b.WriteString(fmt.Sprintf("- %s（%s）\n", wikilink(trimMD(c.Target), c.Name), sanitizeInlineText(c.Tag)))
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// ParseFrontmatter extracts the YAML frontmatter of a rendered note.
func ParseFrontmatter(markdown string) (map[string]any, error) {
	if !strings.HasPrefix(markdown, "---\n") {
		return nil, fmt.Errorf("missing frontmatter delimiter")
	}
	rest := markdown[len("---\n"):]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		return nil, fmt.Errorf("missing closing frontmatter delimiter")
	}
	var out map[string]any
	if err := yaml.Unmarshal([]byte(rest[:end]), &out); err != nil {
		return nil, fmt.Errorf("parse frontmatter: %w", err)
	}
	return out, nil
}
