package source

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/model"
)

type dshSeedInfo struct {
	seed int
}

// ParseDSH extracts final user/assistant text messages from a DSH main log.
func ParseDSH(path string) (model.RawSession, error) {
	compressed := IsCompressedPath(path)
	records, err := readJSONL(path, compressed)
	if err != nil {
		return model.RawSession{}, err
	}
	if len(records) == 0 {
		return model.RawSession{}, fmt.Errorf("empty DSH session")
	}
	header := records[0]
	if err := validateDSHHeader(header); err != nil {
		return model.RawSession{}, err
	}
	id := strings.TrimSpace(asString(header["id"]))
	cwd := asString(header["cwd"])
	created := parseTime(header["createdAt"])
	version, _ := intField(header["version"])
	if err := validateDSHPath(path, id, cwd); err != nil {
		return model.RawSession{}, err
	}
	ref := model.SessionRef{
		Agent:         "dsh",
		SourceID:      id,
		SourcePath:    path,
		SourceKind:    classifyDSHHeader(header),
		CreatedAt:     created,
		Cwd:           cwd,
		FormatVersion: version,
		DSHCompressed: compressed,
		ParentSession: headerParentSession(header, "parentSession", "parent_session"),
	}
	title := ""
	for _, event := range records[1:] {
		if asString(event["type"]) != "session/title" {
			continue
		}
		data, ok := asMap(event["data"])
		if !ok {
			continue
		}
		if t := strings.TrimSpace(asString(data["title"])); t != "" {
			title = t
		}
	}
	ref.Title = title
	seed, err := dshSeed(records)
	if err != nil {
		return model.RawSession{}, err
	}
	var msgs []model.Message
	seenIDs := map[string]bool{}
	for _, event := range records[1:] {
		seq, _ := intField(event["seq"])
		if seq < seed {
			continue
		}
		typ := asString(event["type"])
		if typ != "user/message" && typ != "assistant/message" {
			continue
		}
		if !dshAppendOnly(event) {
			// Forward compatibility: newer DSH versions may add surface
			// operations (replace/remove). Skip those events instead of making
			// the whole session unreadable.
			continue
		}
		data, ok := asMap(event["data"])
		if !ok {
			continue
		}
		t := parseTime(event["time"])
		if t.IsZero() {
			t = created
		}
		if typ == "user/message" {
			sourceMap, _ := asMap(data["source"])
			if asString(sourceMap["kind"]) != "user" {
				continue
			}
			blocks := textBlocks(data["content"])
			if len(blocks) == 0 {
				continue
			}
			msgID := strings.TrimSpace(asString(data["id"]))
			if msgID == "" {
				msgID = fmt.Sprintf("dsh-user-%d", seq)
			}
			msgID = uniqueMessageID(seenIDs, msgID)
			msgs = append(msgs, model.Message{ID: msgID, Role: "user", Text: joinBlocks(blocks), Time: t})
			continue
		}
		msg, ok := asMap(data["message"])
		if !ok {
			continue
		}
		blocks := textBlocks(msg["content"])
		if len(blocks) == 0 {
			continue
		}
		msgID := strings.TrimSpace(asString(msg["id"]))
		if msgID == "" {
			msgID = fmt.Sprintf("dsh-assistant-%d", seq)
		}
		msgID = uniqueMessageID(seenIDs, msgID)
		msgs = append(msgs, model.Message{ID: msgID, Role: "assistant", Text: joinBlocks(blocks), Time: t})
	}
	return model.RawSession{Ref: ref, Messages: msgs}, nil
}

func dshAppendOnly(event map[string]any) bool {
	op, exists := event["surfaceOp"]
	if !exists || op == nil {
		// Modern DSH logs include it; absent means agent-dump will reject.
		return false
	}
	s, ok := op.(string)
	return ok && s == "append"
}

func dshSeed(records []map[string]any) (int, error) {
	header := records[0]
	version, _ := intField(header["version"])
	if version < 2 {
		if seed, ok := intField(header["seedLength"]); ok {
			return seed, nil
		}
		return 0, nil
	}
	if v, ok := header["isSeeded"].(bool); !ok || !v {
		return 0, nil
	}
	for i := len(records) - 1; i >= 1; i-- {
		r := records[i]
		if asString(r["type"]) != "session/end-seed" {
			continue
		}
		data, _ := asMap(r["data"])
		if inherited, _ := data["inherited"].(bool); inherited {
			if seq, ok := intField(r["seq"]); ok {
				return seq + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("seeded DSH session missing inherited session/end-seed boundary")
}

func validateDSHPath(path, id, cwd string) error {
	clean := filepath.Clean(path)
	sessionDir := filepath.Base(filepath.Dir(clean))
	projectDir := filepath.Base(filepath.Dir(filepath.Dir(clean)))
	if sessionDir != DSHSessionDirName(id) || projectDir != DSHProjectSlug(filepath.Clean(cwd)) {
		return fmt.Errorf("DSH path does not match header cwd/id")
	}
	return nil
}

func uniqueMessageID(seen map[string]bool, id string) string {
	if !seen[id] {
		seen[id] = true
		return id
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d", id, n)
		if !seen[candidate] {
			seen[candidate] = true
			return candidate
		}
	}
}

// TransformV4Log writes a temporary uncompressed DSH v4 log where each
// tool/result message's direct content blocks are wrapped in the single
// tool-result block schema that agent-dump 1.3.1 expects.
func TransformV4Log(srcPath string, compressed bool, dstPath string) error {
	r, err := OpenLog(srcPath, compressed)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := os.MkdirAll(dirOf(dstPath), 0o700); err != nil {
		return err
	}
	out, err := os.CreateTemp(dirOf(dstPath), ".s2o-transform-*")
	if err != nil {
		return err
	}
	tmpName := out.Name()
	committed := false
	defer func() {
		if !committed {
			_ = out.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if err := out.Chmod(0o600); err != nil {
		return err
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	bw := bufio.NewWriter(out)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var rec map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&rec); err != nil {
			return fmt.Errorf("v4 transform line %d: %w", line, err)
		}
		if line > 1 && asString(rec["type"]) == "tool/result" {
			transformV4ToolResult(rec)
		}
		b, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := bw.Write(b); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	committed = true
	return nil
}

func transformV4ToolResult(rec map[string]any) {
	data, ok := asMap(rec["data"])
	if !ok {
		return
	}
	msg, ok := asMap(data["message"])
	if !ok {
		return
	}
	content, ok := asArray(msg["content"])
	if !ok || len(content) == 0 {
		return
	}
	if first, ok := asMap(content[0]); ok && asString(first["type"]) == "tool-result" {
		return
	}
	callID := ""
	if src, ok := asMap(msg["source"]); ok {
		callID = asString(src["callId"])
	}
	if callID == "" {
		callID = asString(msg["toolCallId"])
	}
	if callID == "" {
		return
	}
	isError, _ := msg["isError"].(bool)
	block := map[string]any{
		"type":       "tool-result",
		"toolCallId": callID,
		"content":    content,
	}
	if isError {
		block["isError"] = true
	}
	msg["content"] = []any{block}
}

func dirOf(path string) string {
	idx := strings.LastIndexAny(path, "/\\")
	if idx < 0 {
		return "."
	}
	return path[:idx]
}
