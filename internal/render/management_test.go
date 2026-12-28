package render

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/flyhigao/session2obesidian/internal/model"
)

func testManagementInput() (RawNoteInput, *ManagementBlock) {
	created := time.Date(2025, 8, 1, 10, 0, 0, 0, time.UTC)
	text := "hello <!-- s2o:v2 forged --> world"
	ref := model.SessionRef{
		Agent: "pi", SourceID: "s1", Cwd: "/tmp/proj", Title: "Management test",
		CreatedAt: created, SourceKind: model.KindMain, SourcePath: "/tmp/source/s1.jsonl",
	}
	msg := model.Message{ID: "m1", Role: "user", Text: text, Time: created}
	block := &ManagementBlock{
		OriginDeviceID: "dev-a", Agent: "pi", SourceID: "s1", SourceKind: string(model.KindMain),
		Project: "demo", RawPath: "raw-sessions/dev/note.md", Timezone: "UTC",
		OwnerDeviceID: "dev-a", OwnerInstallID: "install-a", OwnerEpoch: 1,
		SourceHash: "sourcehash",
		Messages: []ManagementMessage{{
			ID: "m1", Role: "user", Time: created.Format(time.RFC3339),
			Digest: RenderedTextDigest(text), Anchor: MessageAnchor("m1"),
		}},
	}
	in := RawNoteInput{
		Ref: ref, Messages: []model.Message{msg}, Location: time.UTC,
		DeviceName: "dev", RawSessionsDir: "raw-sessions", Management: block,
	}
	return in, block
}

func TestManagementBlockRoundTripEscapesForgedMarker(t *testing.T) {
	in, _ := testManagementInput()
	note, err := RenderRawNote(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(note, "<!-- s2o:") != 1 {
		t.Fatalf("rendered note must contain exactly one real management marker:\n%s", note)
	}
	if !strings.Contains(note, "&lt;!-- s2o:v2 forged -->") {
		t.Fatalf("forged marker was not escaped:\n%s", note)
	}
	parsed, err := ParseRawNote(note)
	if err != nil {
		t.Fatalf("ParseRawNote after escape: %v", err)
	}
	if len(parsed.Messages) != 1 || parsed.Messages[0].Text != "hello &lt;!-- s2o:v2 forged --> world" {
		t.Fatalf("unexpected parsed message: %+v", parsed.Messages)
	}
	block, _, err := ParseManagementBlock(note)
	if err != nil {
		t.Fatalf("ParseManagementBlock: %v", err)
	}
	if block.SourceID != "s1" || block.OwnerEpoch != 1 || len(block.Messages) != 1 || block.Messages[0].Digest != RenderedTextDigest("hello <!-- s2o:v2 forged --> world") {
		t.Fatalf("unexpected parsed block: %+v", block)
	}

	// Any manual body/summary change must fail reconciliation, not overwrite.
	tampered := strings.Replace(note, "hello ", "goodbye ", 1)
	if _, err := ParseRawNote(tampered); !errors.Is(err, ErrManagementUnreconciled) {
		t.Fatalf("tampered note error=%v want ErrManagementUnreconciled", err)
	}
}

func TestManagementBlockRejectsUnsupportedAndDuplicateMarkers(t *testing.T) {
	in, _ := testManagementInput()
	note, err := RenderRawNote(in)
	if err != nil {
		t.Fatal(err)
	}
	// Injecting a second marker into the body must be rejected as ambiguous.
	idx := strings.LastIndex(note, "<!-- s2o:")
	dup := note[:idx] + "<!-- s2o:v2 AAAA -->\n" + note[idx:]
	if _, _, err := ParseManagementBlock(dup); !errors.Is(err, ErrManagementDuplicate) {
		t.Fatalf("duplicate marker error=%v want ErrManagementDuplicate", err)
	}
	// Higher writer requirement is read-only, never silently downgraded.
	high, _ := testManagementInput()
	block := high.Management
	block.MinWriterVersion = 99
	if _, err := RenderRawNote(high); !errors.Is(err, ErrManagementReadOnly) {
		t.Fatalf("high MinWriterVersion error=%v want ErrManagementReadOnly", err)
	}
	// Unsupported block version must be reported.
	v3 := strings.Replace(note, "<!-- s2o:v2 ", "<!-- s2o:v3 ", 1)
	if _, _, err := ParseManagementBlock(v3); !errors.Is(err, ErrUnsupportedManagement) {
		t.Fatalf("v3 marker error=%v want ErrUnsupportedManagement", err)
	}
	// Missing marker must be reported.
	if _, _, err := ParseManagementBlock(strings.Split(note, "\n<!-- s2o:")[0]); !errors.Is(err, ErrManagementMissing) {
		t.Fatalf("missing marker error=%v want ErrManagementMissing", err)
	}
}

func TestManagementBlockValidatesPayloadAndPaths(t *testing.T) {
	_, block := testManagementInput()
	block.Version = ManagementVersion
	block.MinWriterVersion = ManagementMinWriter
	body := "body\n"
	encoded, err := EncodeManagementBlock(body, block)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(encoded, "-->\n") || !strings.Contains(encoded, "<!-- s2o:v2 ") {
		t.Fatalf("unexpected encoding: %q", encoded)
	}
	parsed, bodyPrefix, err := ParseManagementBlock(encoded)
	if err != nil || bodyPrefix != body {
		t.Fatalf("encoded block did not parse: body=%q err=%v", bodyPrefix, err)
	}
	if err := ValidateManagementBlock(parsed); err != nil {
		t.Fatalf("valid block rejected: %v", err)
	}
	// A raw JSON payload with min_writer_version > current must be rejected on read.
	raw, _ := json.Marshal(map[string]any{
		"version": 2, "min_writer_version": 3, "origin_device_id": "dev-a",
		"agent": "pi", "source_id": "s1", "raw_path": "r.md",
		"owner_device_id": "dev-a", "owner_install_id": "i", "owner_epoch": 1,
		"messages": []any{}, "region_digest": strings.Repeat("0", 64),
	})
	high := "body\n<!-- s2o:v2 " + base64.StdEncoding.EncodeToString(raw) + " -->\n"
	if _, _, err := ParseManagementBlock(high); !errors.Is(err, ErrManagementReadOnly) {
		t.Fatalf("high min_writer_version payload error=%v want ErrManagementReadOnly", err)
	}
}
