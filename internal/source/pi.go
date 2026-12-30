package source

import (
	"fmt"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/model"
)

type piEntry struct {
	seq int
	m   map[string]any
}

// ParsePi extracts the active branch's final user/assistant text messages.
// Thinking, tool calls, tool results, system/custom messages are excluded.
func ParsePi(path string) (model.RawSession, error) {
	records, err := readJSONL(path, false)
	if err != nil {
		return model.RawSession{}, err
	}
	if len(records) == 0 {
		return model.RawSession{}, fmt.Errorf("empty Pi session")
	}
	header := records[0]
	if asString(header["type"]) != "session" {
		return model.RawSession{}, fmt.Errorf("first line is not a Pi session header")
	}
	id := strings.TrimSpace(asString(header["id"]))
	cwd := asString(header["cwd"])
	created := parseTime(header["timestamp"])
	if id == "" || cwd == "" || created.IsZero() {
		return model.RawSession{}, fmt.Errorf("invalid Pi session header")
	}
	version, _ := intField(header["version"])
	ref := model.SessionRef{
		Agent:         "pi",
		SourceID:      id,
		SourcePath:    path,
		SourceKind:    classifyPiHeader(header),
		CreatedAt:     created,
		Cwd:           cwd,
		FormatVersion: version,
		ParentSession: headerParentSession(header, "parentSession", "parent_session", "parentId"),
	}

	var entries []piEntry
	for i := 1; i < len(records); i++ {
		r := records[i]
		t := asString(r["type"])
		// agent-dump ignores title records when building the branch too.
		if t == "session" || t == "title" {
			continue
		}
		entries = append(entries, piEntry{seq: i, m: r})
	}
	branch := piActiveBranch(entries)
	edits := map[string]any{}
	for _, e := range branch {
		if asString(e.m["type"]) != "context_edit" {
			continue
		}
		target := strings.TrimSpace(asString(e.m["targetId"]))
		if target == "" {
			continue
		}
		rep, present := e.m["replacement"]
		if present {
			edits[target] = rep
		}
	}

	var msgs []model.Message
	seenIDs := map[string]bool{}
	var ignoredExportIDs []string
	for _, e := range branch {
		r := e.m
		if asString(r["type"]) != "message" {
			continue
		}
		msg, ok := asMap(r["message"])
		if !ok {
			continue
		}
		role := strings.TrimSpace(asString(msg["role"]))
		if role != "user" && role != "assistant" {
			continue
		}
		msgID := strings.TrimSpace(asString(r["id"]))
		if msgID == "" {
			return model.RawSession{}, fmt.Errorf("Pi message without id at record %d", e.seq+1)
		}
		rep, hasRep := edits[msgID]
		if hasRep && rep == nil {
			continue
		}
		content := msg["content"]
		if hasRep && rep != nil {
			if rm, ok := asMap(rep); ok {
				if c, ok := rm["content"]; ok {
					content = c
				} else {
					content = rep
				}
			} else {
				content = rep
			}
		}
		blocks := textBlocks(content)
		if len(blocks) == 0 {
			// agent-dump turns empty assistant stopReason=error messages into
			// text from errorMessage. Keep them out of the archive and record
			// the ID so export validation can ignore that synthetic text.
			if role == "assistant" && !hasRep && asString(msg["stopReason"]) == "error" {
				if strings.TrimSpace(asString(msg["errorMessage"])) != "" {
					ignoredExportIDs = append(ignoredExportIDs, msgID)
				}
			}
			continue
		}
		t := parseTime(msg["timestamp"])
		if t.IsZero() {
			t = parseTime(r["timestamp"])
		}
		if t.IsZero() {
			t = created
		}
		msgs = append(msgs, model.Message{
			ID:   uniqueMessageID(seenIDs, msgID),
			Role: role,
			Text: joinBlocks(blocks),
			Time: t,
		})
	}
	return model.RawSession{Ref: ref, Messages: msgs, IgnoredExportIDs: ignoredExportIDs}, nil
}

// piActiveBranch mirrors agent-dump's Pi branch walk.
func piActiveBranch(entries []piEntry) []piEntry {
	leaf := -1
	for i := len(entries) - 1; i >= 0; i-- {
		if strings.TrimSpace(asString(entries[i].m["id"])) != "" {
			leaf = i
			break
		}
	}
	if leaf < 0 {
		return append([]piEntry(nil), entries...)
	}
	index := make(map[string]int, len(entries))
	for i, e := range entries {
		if id := strings.TrimSpace(asString(e.m["id"])); id != "" {
			index[id] = i
		}
	}
	var rev []int
	seen := map[int]bool{}
	cur := leaf
	for {
		if seen[cur] {
			break
		}
		seen[cur] = true
		rev = append(rev, cur)
		parent, ok := entries[cur].m["parentId"]
		if !ok || parent == nil {
			break
		}
		parentID, ok := parent.(string)
		if !ok || parentID == "" {
			break
		}
		prev, ok := index[parentID]
		if !ok {
			break
		}
		cur = prev
	}
	out := make([]piEntry, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		out = append(out, entries[rev[i]])
	}
	return out
}
