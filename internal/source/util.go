package source

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/model"
	"github.com/klauspost/compress/zstd"
)

const (
	maxLineBytes = 64 * 1024 * 1024
	maxLogBytes  = 256 * 1024 * 1024
)

var dshGenerationRe = regexp.MustCompile(`^session(?:\.v(\d+))?\.jsonl(\.zstd)?$`)

// LogReader wraps a plain or zstd-compressed DSH log.
type LogReader struct {
	io.Reader
	file *os.File
	zr   *zstd.Decoder
}

func (l *LogReader) Close() error {
	if l.zr != nil {
		l.zr.Close()
	}
	if l.file != nil {
		return l.file.Close()
	}
	return nil
}

func OpenLog(path string, compressed bool) (*LogReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !compressed {
		return &LogReader{Reader: f, file: f}, nil
	}
	zr, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1))
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("open zstd: %w", err)
	}
	return &LogReader{Reader: zr, file: f, zr: zr}, nil
}

func IsCompressedPath(path string) bool {
	return strings.HasSuffix(path, ".zstd")
}

func parseDSHGeneration(name string) (int, bool, bool) {
	m := dshGenerationRe.FindStringSubmatch(name)
	if m == nil {
		return 0, false, false
	}
	version := 0
	if m[1] != "" {
		v, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, false, false
		}
		version = v
	}
	return version, m[2] != "", true
}

// DSHProjectSlug mirrors DSH/agent-dump's directory name for a working directory.
func DSHProjectSlug(cwd string) string {
	if cwd == "" {
		return ""
	}
	var slug strings.Builder
	separator := false
	for _, r := range cwd {
		if r == '/' || r == '\\' || r == ':' {
			if !separator {
				slug.WriteByte('-')
			}
			separator = true
		} else {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
				slug.WriteRune(r)
			} else {
				fmt.Fprintf(&slug, "~%04X", r)
			}
			separator = false
		}
	}
	s := strings.TrimLeft(slug.String(), "-")
	if s == "" {
		return "--root--"
	}
	if len(s) > 251 {
		s = s[:251]
	}
	return "--" + s + "--"
}

// SessionPathComponent returns the human-readable cwd slug used in vault paths.
func SessionPathComponent(cwd string) string {
	slug := DSHProjectSlug(cwd)
	if slug == "" {
		return "unknown"
	}
	slug = strings.TrimPrefix(slug, "--")
	slug = strings.TrimSuffix(slug, "--")
	slug = strings.Trim(slug, "-")
	if slug == "" {
		return "unknown"
	}
	return slug
}

// DSHSessionDirName encodes a session id the way DSH names its session dir.
func DSHSessionDirName(id string) string {
	if id == "" {
		return ""
	}
	if id == "." || id == ".." {
		return strings.Repeat("~002E", len(id))
	}
	var out strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			out.WriteRune(r)
		} else {
			fmt.Fprintf(&out, "~%04X", r)
		}
	}
	return out.String()
}

// parseTime accepts RFC3339 strings and epoch milliseconds/seconds numbers.
func parseTime(v any) time.Time {
	switch x := v.(type) {
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return time.Time{}
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.UTC()
			}
		}
		// numeric string
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return epochTime(f)
		}
	case float64:
		return epochTime(x)
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return epochTime(f)
		}
	case int64:
		return epochTime(float64(x))
	case int:
		return epochTime(float64(x))
	}
	return time.Time{}
}

func epochTime(v float64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	// Current millisecond timestamps are ~1.7e12; seconds ~1.7e9.
	if v > 1e11 {
		sec := int64(v / 1000)
		nsec := int64(v-float64(sec)*1000) * int64(time.Millisecond)
		return time.Unix(sec, nsec).UTC()
	}
	sec := int64(v)
	nsec := int64((v - float64(sec)) * float64(time.Second))
	return time.Unix(sec, nsec).UTC()
}

func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func asArray(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

func textBlocks(content any) []string {
	var out []string
	if s, ok := content.(string); ok {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		return out
	}
	arr, ok := asArray(content)
	if !ok {
		return nil
	}
	for _, item := range arr {
		switch b := item.(type) {
		case string:
			if strings.TrimSpace(b) != "" {
				out = append(out, b)
			}
		case map[string]any:
			if asString(b["type"]) != "text" {
				continue
			}
			t := asString(b["text"])
			if strings.TrimSpace(t) != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func joinBlocks(blocks []string) string {
	if len(blocks) == 0 {
		return ""
	}
	if len(blocks) == 1 {
		return blocks[0]
	}
	return strings.Join(blocks, "\n\n")
}

func readJSONL(path string, compressed bool) ([]map[string]any, error) {
	r, err := OpenLog(path, compressed)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	limited := &io.LimitedReader{R: r, N: maxLogBytes + 1}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, 64*1024), maxLineBytes)
	var out []map[string]any
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if limited.N <= 0 {
		return nil, fmt.Errorf("read %s: log exceeds %d bytes", path, maxLogBytes)
	}
	return out, nil
}

func firstJSONLine(path string, compressed bool) (map[string]any, error) {
	r, err := OpenLog(path, compressed)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	br := bufio.NewReaderSize(r, 64*1024)
	var line []byte
	for {
		part, isPrefix, err := br.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, part...)
		if !isPrefix {
			break
		}
		if len(line) > maxLineBytes {
			return nil, fmt.Errorf("header line too long")
		}
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

func intField(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i), true
		}
		if f, err := x.Float64(); err == nil {
			return int(f), true
		}
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	}
	return 0, false
}

// LatestDSHLog picks the newest generation log in a session directory.
func LatestDSHLog(dir string) (path string, version int, compressed bool, ok bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", 0, false, false
	}
	type cand struct {
		path       string
		version    int
		compressed bool
		mtime      time.Time
	}
	var cands []cand
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		v, comp, valid := parseDSHGeneration(e.Name())
		if !valid {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		cands = append(cands, cand{filepath.Join(dir, e.Name()), v, comp, info.ModTime()})
	}
	if len(cands) == 0 {
		return "", 0, false, false
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].version != cands[j].version {
			return cands[i].version > cands[j].version
		}
		if !cands[i].mtime.Equal(cands[j].mtime) {
			return cands[i].mtime.After(cands[j].mtime)
		}
		return cands[i].path > cands[j].path
	})
	c := cands[0]
	return c.path, c.version, c.compressed, true
}

var _ = model.KindMain
