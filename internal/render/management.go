package render

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	ManagementVersion   = 2
	ManagementMinWriter = 2
	managementMarker    = "<!-- s2o:v"
)

var (
	ErrManagementMissing      = errors.New("management block missing")
	ErrManagementDuplicate    = errors.New("management block duplicate or forged")
	ErrManagementMalformed    = errors.New("management block malformed")
	ErrUnsupportedManagement  = errors.New("unsupported management block version")
	ErrManagementReadOnly     = errors.New("management block requires a newer s2o writer; note is read-only")
	ErrManagementUnreconciled = errors.New("management block cannot be reconciled with note body")
)

// ManagementBlock is the canonical, redacted structural metadata stored as a
// single HTML comment at the end of every rendered raw note. It never contains
// raw message text, local config paths or credentials.
type ManagementBlock struct {
	Version          int                  `json:"version"`
	MinWriterVersion int                  `json:"min_writer_version"`
	OriginDeviceID   string               `json:"origin_device_id"`
	Agent            string               `json:"agent"`
	SourceID         string               `json:"source_id"`
	SourceKind       string               `json:"source_kind,omitempty"`
	Project          string               `json:"project,omitempty"`
	RawPath          string               `json:"raw_path"`
	Timezone         string               `json:"timezone,omitempty"`
	ParentSession    string               `json:"parent_session,omitempty"`
	ParentNote       string               `json:"parent_note,omitempty"`
	Title            string               `json:"title,omitempty"`
	StartedAt        string               `json:"started_at,omitempty"`
	OwnerDeviceID    string               `json:"owner_device_id"`
	OwnerInstallID   string               `json:"owner_install_id"`
	OwnerEpoch       int                  `json:"owner_epoch"`
	RulesVersion     string               `json:"rules_version,omitempty"`
	RulesHash        string               `json:"rules_hash,omitempty"`
	VocabVersion     int                  `json:"vocab_version,omitempty"`
	VocabHash        string               `json:"vocab_hash,omitempty"`
	SourceHash       string               `json:"source_hash,omitempty"`
	Messages         []ManagementMessage  `json:"messages"`
	Concepts         []ManagementConcept  `json:"concepts,omitempty"`
	Relations        []ManagementRelation `json:"relations,omitempty"`
	MessageOverrides []ManagementOverride `json:"message_overrides,omitempty"`
	Managed          []ManagementMember   `json:"managed,omitempty"`
	RegionDigest     string               `json:"region_digest"`
}

type ManagementMessage struct {
	ID        string `json:"id"`
	Branch    string `json:"branch,omitempty"`
	Role      string `json:"role,omitempty"`
	Time      string `json:"time,omitempty"`
	Digest    string `json:"digest"`
	Anchor    string `json:"anchor"`
	Withdrawn bool   `json:"withdrawn,omitempty"`
}

type ManagementConcept struct {
	ConceptID string   `json:"concept_id"`
	Name      string   `json:"name,omitempty"`
	Target    string   `json:"target,omitempty"`
	Tag       string   `json:"tag,omitempty"`
	Evidence  []string `json:"evidence,omitempty"`
	Excluded  bool     `json:"excluded,omitempty"`
	Manual    bool     `json:"manual,omitempty"`
	Locked    bool     `json:"locked,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

type ManagementRelation struct {
	RelationID    string   `json:"relation_id"`
	Name          string   `json:"name,omitempty"`
	SourceConcept string   `json:"source_concept"`
	TargetConcept string   `json:"target_concept"`
	Target        string   `json:"target,omitempty"`
	Projection    string   `json:"projection,omitempty"`
	Evidence      []string `json:"evidence,omitempty"`
}

type ManagementOverride struct {
	MessageID string `json:"message_id"`
	Action    string `json:"action"`
	Reason    string `json:"reason,omitempty"`
}

type ManagementMember struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	Revision string `json:"revision,omitempty"`
}

// regionDigest returns the digest of the note body before the management block.
func regionDigest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// EncodeManagementBlock appends a canonical versioned management block to body.
// body is everything before the block and is returned with the digest bound to it.
func EncodeManagementBlock(body string, block *ManagementBlock) (string, error) {
	if block == nil {
		return "", errors.New("nil management block")
	}
	prefix := strings.TrimRight(body, "\n") + "\n"
	b := *block
	b.Version = ManagementVersion
	if b.MinWriterVersion < ManagementMinWriter {
		b.MinWriterVersion = ManagementMinWriter
	}
	b.RegionDigest = regionDigest(prefix)
	if err := validateManagementBlock(&b, false); err != nil {
		return "", err
	}
	raw, err := json.Marshal(&b)
	if err != nil {
		return "", fmt.Errorf("marshal management block: %w", err)
	}
	payload := base64.StdEncoding.EncodeToString(raw)
	return prefix + fmt.Sprintf("<!-- s2o:v%d %s -->\n", ManagementVersion, payload), nil
}

// ValidateManagementBlock performs structural validation and returns a copy.
func ValidateManagementBlock(block *ManagementBlock) error {
	if block == nil {
		return ErrManagementMissing
	}
	b := *block
	return validateManagementBlock(&b, true)
}

func validateManagementBlock(b *ManagementBlock, checkDigest bool) error {
	if b.Version != ManagementVersion || b.MinWriterVersion < ManagementMinWriter {
		if b.Version == ManagementVersion && b.MinWriterVersion > ManagementVersion {
			return ErrManagementReadOnly
		}
		return ErrUnsupportedManagement
	}
	if b.MinWriterVersion > ManagementVersion {
		return ErrManagementReadOnly
	}
	if strings.TrimSpace(b.OriginDeviceID) == "" || strings.TrimSpace(b.Agent) == "" || strings.TrimSpace(b.SourceID) == "" || strings.TrimSpace(b.RawPath) == "" {
		return fmt.Errorf("%w: missing identity fields", ErrManagementMalformed)
	}
	if strings.TrimSpace(b.OwnerDeviceID) == "" || strings.TrimSpace(b.OwnerInstallID) == "" || b.OwnerEpoch < 1 {
		return fmt.Errorf("%w: invalid owner binding", ErrManagementMalformed)
	}
	if checkDigest && len(b.RegionDigest) != 64 {
		return fmt.Errorf("%w: invalid region digest", ErrManagementMalformed)
	}
	ids := map[string]bool{}
	anchors := map[string]bool{}
	for _, m := range b.Messages {
		if strings.TrimSpace(m.ID) == "" || strings.TrimSpace(m.Digest) == "" || strings.TrimSpace(m.Anchor) == "" {
			return fmt.Errorf("%w: incomplete message metadata", ErrManagementMalformed)
		}
		if ids[m.ID] {
			return fmt.Errorf("%w: duplicate message id %q", ErrManagementMalformed, m.ID)
		}
		ids[m.ID] = true
		if anchors[m.Anchor] {
			return fmt.Errorf("%w: duplicate anchor %q", ErrManagementMalformed, m.Anchor)
		}
		anchors[m.Anchor] = true
	}
	for _, rel := range b.Relations {
		if strings.TrimSpace(rel.RelationID) == "" || strings.TrimSpace(rel.SourceConcept) == "" || strings.TrimSpace(rel.TargetConcept) == "" {
			return fmt.Errorf("%w: invalid relation entry", ErrManagementMalformed)
		}
	}
	return nil
}

// ParseManagementBlock extracts and verifies the unique trailing management
// block. It returns the parsed block and the body prefix before the block.
func ParseManagementBlock(markdown string) (*ManagementBlock, string, error) {
	// Frontmatter is YAML data, not note body; a literal marker there must not
	// make the rendered note unparsable or look like a duplicate block.
	bodyStart := 0
	if strings.HasPrefix(markdown, "---\n") {
		if end := strings.Index(markdown[len("---\n"):], "\n---\n"); end >= 0 {
			bodyStart = len("---\n") + end + len("\n---\n")
		}
	}
	bodyPart := markdown[bodyStart:]
	if strings.Count(bodyPart, "<!-- s2o:") == 0 {
		return nil, "", ErrManagementMissing
	}
	if strings.Count(bodyPart, "<!-- s2o:") != 1 {
		return nil, "", ErrManagementDuplicate
	}
	idx := strings.LastIndex(markdown, managementMarker)
	if idx < bodyStart {
		return nil, "", ErrManagementMalformed
	}
	// The marker may be preceded by a newline and must be the final line.
	if idx > 0 && markdown[idx-1] != '\n' {
		return nil, "", fmt.Errorf("%w: block must start on its own line", ErrManagementMalformed)
	}
	rest := markdown[idx:]
	lineEnd := strings.IndexByte(rest, '\n')
	line := rest
	tail := ""
	if lineEnd >= 0 {
		line = rest[:lineEnd]
		tail = strings.TrimSpace(rest[lineEnd+1:])
	}
	if tail != "" {
		return nil, "", fmt.Errorf("%w: unexpected content after management block", ErrManagementMalformed)
	}
	if !strings.HasPrefix(line, "<!-- s2o:v") || !strings.HasSuffix(line, " -->") {
		return nil, "", ErrManagementMalformed
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "<!-- "), " -->"))
	space := strings.IndexByte(inner, ' ')
	if space <= 0 || !strings.HasPrefix(inner, "s2o:v") {
		return nil, "", ErrManagementMalformed
	}
	verToken := strings.TrimPrefix(inner[:space], "s2o:v")
	ver, err := strconv.Atoi(verToken)
	if err != nil || ver <= 0 {
		return nil, "", ErrManagementMalformed
	}
	if ver != ManagementVersion {
		return nil, "", fmt.Errorf("%w: v%d", ErrUnsupportedManagement, ver)
	}
	payload := strings.TrimSpace(inner[space+1:])
	if payload == "" || len(payload) > 8<<20 {
		return nil, "", fmt.Errorf("%w: invalid payload size", ErrManagementMalformed)
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return nil, "", fmt.Errorf("%w: invalid base64: %v", ErrManagementMalformed, err)
	}
	var b ManagementBlock
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, "", fmt.Errorf("%w: invalid json: %v", ErrManagementMalformed, err)
	}
	if err := ValidateManagementBlock(&b); err != nil {
		return nil, "", err
	}
	body := markdown[:idx]
	if !strings.HasSuffix(body, "\n") {
		return nil, "", fmt.Errorf("%w: missing newline before block", ErrManagementMalformed)
	}
	if regionDigest(body) != b.RegionDigest {
		return nil, "", fmt.Errorf("%w: region digest mismatch", ErrManagementUnreconciled)
	}
	return &b, body, nil
}

// ParsedNoteMessage is a redacted message recovered from a rendered raw note.
type ParsedNoteMessage struct {
	Role   string
	Text   string
	Anchor string
}

type ParsedRawNote struct {
	Frontmatter map[string]any
	Title       string
	Messages    []ParsedNoteMessage
	Body        string
}

var (
	noteHeadingRE = regexp.MustCompile(`^### 消息 (\d+) · (user|assistant)(?: · ([0-9]{2}:[0-9]{2}:[0-9]{2}))?$`)
	noteAnchorRE  = regexp.MustCompile(`^\^([a-zA-Z0-9_-]+)$`)
)

// ParseRawNote parses a rendered raw note (frontmatter, title, messages).
// It is only used for rebuild preview/confirmation and never mutates the note.
func ParseRawNote(markdown string) (*ParsedRawNote, error) {
	block, body, err := ParseManagementBlock(markdown)
	if err != nil {
		return nil, err
	}
	_ = block
	fm, err := ParseFrontmatter(body)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(body, "\n")
	title := ""
	convIdx := -1
	for i, line := range lines {
		if title == "" && strings.HasPrefix(line, "# ") {
			title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
		if line == "## 对话" {
			convIdx = i
			break
		}
	}
	if convIdx < 0 {
		return nil, fmt.Errorf("%w: missing conversation section", ErrManagementUnreconciled)
	}
	out := &ParsedRawNote{Frontmatter: fm, Title: title, Body: body}
	i := convIdx + 1
	for i < len(lines) {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			i++
			continue
		}
		if strings.HasPrefix(line, "<!-- s2o:") {
			break
		}
		m := noteHeadingRE.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("%w: unexpected line in conversation section: %q", ErrManagementUnreconciled, line)
		}
		role := m[2]
		i++
		if i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
		var msgLines []string
		anchor := ""
		for i < len(lines) {
			am := noteAnchorRE.FindStringSubmatch(lines[i])
			if am != nil {
				anchor = am[1]
				i++
				break
			}
			msgLines = append(msgLines, lines[i])
			i++
		}
		if anchor == "" {
			return nil, fmt.Errorf("%w: message %s missing anchor", ErrManagementUnreconciled, m[1])
		}
		text := strings.Join(msgLines, "\n")
		text = strings.TrimSuffix(text, "\n")
		out.Messages = append(out.Messages, ParsedNoteMessage{Role: role, Text: text, Anchor: anchor})
		// Skip blank line separating messages.
		if i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
	}
	if len(out.Messages) != len(block.Messages) {
		return nil, fmt.Errorf("%w: note has %d messages, block has %d", ErrManagementUnreconciled, len(out.Messages), len(block.Messages))
	}
	for i := range out.Messages {
		b := block.Messages[i]
		if out.Messages[i].Anchor != b.Anchor {
			return nil, fmt.Errorf("%w: message %d anchor mismatch", ErrManagementUnreconciled, i+1)
		}
		if b.Role != "" && out.Messages[i].Role != b.Role {
			return nil, fmt.Errorf("%w: message %d role mismatch", ErrManagementUnreconciled, i+1)
		}
		sum := sha256.Sum256([]byte(out.Messages[i].Text))
		if hex.EncodeToString(sum[:]) != b.Digest {
			return nil, fmt.Errorf("%w: message %d digest mismatch", ErrManagementUnreconciled, i+1)
		}
	}
	return out, nil
}

// EscapeManagementMarker neutralizes attempts to forge a management marker in
// user/session content before rendering.
func EscapeManagementMarker(s string) string {
	return strings.ReplaceAll(s, "<!-- s2o:", "&lt;!-- s2o:")
}

// RenderedText returns the exact message text representation written to a raw
// note. Digests in the management block must bind this representation so a
// forged marker or block-anchor line that is escaped during rendering remains
// reconcilable.
func RenderedText(s string) string {
	s = EscapeManagementMarker(strings.TrimRight(s, "\n"))
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if noteAnchorRE.MatchString(line) {
			lines[i] = "\\" + line
		}
	}
	return strings.Join(lines, "\n")
}

// RenderedTextDigest returns the SHA-256 hex digest of RenderedText.
func RenderedTextDigest(s string) string {
	sum := sha256.Sum256([]byte(RenderedText(s)))
	return hex.EncodeToString(sum[:])
}
