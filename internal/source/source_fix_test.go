package source

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeDSHJSONL(t *testing.T, root, id, cwd string, records []any) string {
	t.Helper()
	dir := filepath.Join(root, "sessions", DSHProjectSlug(cwd), DSHSessionDirName(id))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.v4.jsonl")
	var b strings.Builder
	for _, r := range records {
		b.WriteString(marshalJSONLine(t, r))
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func marshalJSONLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestParseDSHRejectsSeededMissingBoundary(t *testing.T) {
	root := t.TempDir()
	cwd := "/tmp/project"
	now := time.Now().UTC().Format(time.RFC3339)
	path := writeDSHJSONL(t, root, "seed-1", cwd, []any{
		map[string]any{"type": "session", "id": "seed-1", "cwd": cwd, "createdAt": now, "version": 4, "delegationDepth": 0, "isSeeded": true},
		map[string]any{"seq": 1, "type": "user/message", "surfaceOp": "append", "time": now, "data": map[string]any{"id": "m1", "source": map[string]any{"kind": "user"}, "content": "leaked parent prefix"}},
	})
	if _, err := ParseDSH(path); err == nil || !strings.Contains(err.Error(), "end-seed") {
		t.Fatalf("err=%v, want missing end-seed error", err)
	}
}

func TestParseDSHSkipsUnknownSurfaceAndDedupesIDs(t *testing.T) {
	root := t.TempDir()
	cwd := "/tmp/project"
	now := time.Now().UTC().Format(time.RFC3339)
	path := writeDSHJSONL(t, root, "ok-1", cwd, []any{
		map[string]any{"type": "session", "id": "ok-1", "cwd": cwd, "createdAt": now, "version": 4, "delegationDepth": 0},
		map[string]any{"seq": 1, "type": "user/message", "surfaceOp": "replace", "time": now, "data": map[string]any{"id": "m1", "source": map[string]any{"kind": "user"}, "content": "replaced"}},
		map[string]any{"seq": 2, "type": "user/message", "surfaceOp": "append", "time": now, "data": map[string]any{"id": "m2", "source": map[string]any{"kind": "user"}, "content": "first"}},
		map[string]any{"seq": 3, "type": "user/message", "surfaceOp": "append", "time": now, "data": map[string]any{"id": "m2", "source": map[string]any{"kind": "user"}, "content": "second"}},
	})
	ws, err := ParseDSH(path)
	if err != nil {
		t.Fatalf("ParseDSH: %v", err)
	}
	if len(ws.Messages) != 2 || ws.Messages[0].ID != "m2" || ws.Messages[1].ID != "m2-2" {
		t.Fatalf("messages=%+v", ws.Messages)
	}
}

func TestParseDSHRejectsPathMismatch(t *testing.T) {
	root := t.TempDir()
	cwd := "/tmp/project"
	now := time.Now().UTC().Format(time.RFC3339)
	path := writeDSHJSONL(t, root, "wrong-id", cwd, []any{
		map[string]any{"type": "session", "id": "actual-id", "cwd": cwd, "createdAt": now, "version": 4, "delegationDepth": 0},
	})
	if _, err := ParseDSH(path); err == nil || !strings.Contains(err.Error(), "path does not match") {
		t.Fatalf("err=%v, want path mismatch", err)
	}
}
