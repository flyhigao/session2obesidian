package source

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/model"
)

func headerParentSession(header map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := strings.TrimSpace(asString(header[k])); s != "" {
			return s
		}
	}
	return ""
}

func classifyPiHeader(header map[string]any) model.SessionKind {
	for _, k := range []string{"parentSession", "parent_session", "parentId"} {
		if s := asString(header[k]); strings.TrimSpace(s) != "" {
			return model.KindFork
		}
	}
	if d, ok := intField(header["delegationDepth"]); ok && d > 0 {
		return model.KindSubagent
	}
	if origin := strings.ToLower(asString(header["origin"])); strings.TrimSpace(origin) != "" {
		if strings.Contains(origin, "review") {
			return model.KindReview
		}
		return model.KindSubagent
	}
	if kind := strings.ToLower(asString(header["kind"])); strings.Contains(kind, "review") {
		return model.KindReview
	}
	return model.KindMain
}

func classifyDSHHeader(header map[string]any) model.SessionKind {
	if s := asString(header["parentSession"]); strings.TrimSpace(s) != "" {
		return model.KindFork
	}
	if d, ok := intField(header["delegationDepth"]); ok && d > 0 {
		return model.KindSubagent
	}
	if origin := strings.ToLower(strings.TrimSpace(asString(header["origin"]))); origin != "" {
		if strings.Contains(origin, "review") {
			return model.KindReview
		}
		return model.KindSubagent
	}
	return model.KindMain
}

// ScanPiInventory scans Pi session .jsonl files and validates their headers.
func ScanPiInventory(root string) ([]model.SessionRef, []model.Issue) {
	refs, issues, _ := scanPiInventory(root, nil)
	return refs, issues
}

func scanPiInventory(root string, excluded map[string]bool) ([]model.SessionRef, []model.Issue, int) {
	var refs []model.SessionRef
	var issues []model.Issue
	skipped := 0
	info, err := os.Stat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return refs, issues, skipped
		}
		return refs, []model.Issue{{Agent: "pi", Path: root, Error: err.Error()}}, skipped
	}
	if !info.IsDir() {
		return refs, []model.Issue{{Agent: "pi", Path: root, Error: "not a directory"}}, skipped
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			issues = append(issues, model.Issue{Agent: "pi", Path: path, Error: walkErr.Error()})
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		if excluded[filepath.Clean(path)] {
			skipped++
			return nil
		}
		header, err := firstJSONLine(path, false)
		if err != nil {
			issues = append(issues, model.Issue{Agent: "pi", Path: path, Error: "invalid header: " + err.Error()})
			return nil
		}
		if asString(header["type"]) != "session" {
			issues = append(issues, model.Issue{Agent: "pi", Path: path, Error: "not a Pi session header"})
			return nil
		}
		id := strings.TrimSpace(asString(header["id"]))
		if id == "" {
			issues = append(issues, model.Issue{Agent: "pi", Path: path, Error: "missing session id"})
			return nil
		}
		cwd := asString(header["cwd"])
		if strings.TrimSpace(cwd) == "" {
			issues = append(issues, model.Issue{Agent: "pi", Path: path, Error: "missing cwd"})
			return nil
		}
		created := parseTime(header["timestamp"])
		if created.IsZero() {
			issues = append(issues, model.Issue{Agent: "pi", Path: path, Error: "invalid or missing timestamp"})
			return nil
		}
		version, _ := intField(header["version"])
		updatedAt := created
		if st, serr := os.Stat(path); serr == nil {
			updatedAt = st.ModTime().UTC()
		}
		refs = append(refs, model.SessionRef{
			Agent:         "pi",
			SourceID:      id,
			SourcePath:    path,
			SourceKind:    classifyPiHeader(header),
			CreatedAt:     created,
			UpdatedAt:     updatedAt,
			Cwd:           filepath.Clean(cwd),
			FormatVersion: version,
			ParentSession: headerParentSession(header, "parentSession", "parent_session", "parentId"),
			HasParent:     classifyPiHeader(header) == model.KindFork,
		})
		return nil
	})
	if err != nil {
		issues = append(issues, model.Issue{Agent: "pi", Path: root, Error: err.Error()})
	}
	return refs, issues, skipped
}

// ScanDSHInventory scans DSH_HOME/sessions/*/*/session*.jsonl(.zstd).
func ScanDSHInventory(dshHome string) ([]model.SessionRef, []model.Issue) {
	refs, issues, _ := scanDSHInventory(dshHome, nil)
	return refs, issues
}

func scanDSHInventory(dshHome string, excluded map[string]bool) ([]model.SessionRef, []model.Issue, int) {
	var refs []model.SessionRef
	var issues []model.Issue
	skipped := 0
	root := filepath.Join(dshHome, "sessions")
	info, err := os.Stat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return refs, issues, skipped
		}
		return refs, []model.Issue{{Agent: "dsh", Path: root, Error: err.Error()}}, skipped
	}
	if !info.IsDir() {
		return refs, []model.Issue{{Agent: "dsh", Path: root, Error: "not a directory"}}, skipped
	}
	projects, err := os.ReadDir(root)
	if err != nil {
		return refs, []model.Issue{{Agent: "dsh", Path: root, Error: err.Error()}}, skipped
	}
	for _, proj := range projects {
		if !proj.IsDir() {
			continue
		}
		projPath := filepath.Join(root, proj.Name())
		sessions, err := os.ReadDir(projPath)
		if err != nil {
			issues = append(issues, model.Issue{Agent: "dsh", Path: projPath, Error: err.Error()})
			continue
		}
		for _, sess := range sessions {
			if !sess.IsDir() {
				continue
			}
			sessPath := filepath.Join(projPath, sess.Name())
			if sess.Type()&os.ModeSymlink != 0 {
				continue
			}
			if excluded[filepath.Clean(sessPath)] {
				skipped++
				continue
			}
			logPath, fileVer, compressed, ok := LatestDSHLog(sessPath)
			if !ok {
				continue
			}
			if excluded[filepath.Clean(logPath)] {
				skipped++
				continue
			}
			header, err := firstJSONLine(logPath, compressed)
			if err != nil {
				issues = append(issues, model.Issue{Agent: "dsh", Path: logPath, Error: "invalid header: " + err.Error()})
				continue
			}
			if err := validateDSHHeader(header); err != nil {
				issues = append(issues, model.Issue{Agent: "dsh", Path: logPath, Error: err.Error()})
				continue
			}
			id := strings.TrimSpace(asString(header["id"]))
			cwd := filepath.Clean(asString(header["cwd"]))
			if proj.Name() != DSHProjectSlug(cwd) || sess.Name() != DSHSessionDirName(id) {
				issues = append(issues, model.Issue{Agent: "dsh", Path: logPath, Error: "path does not match header cwd/id"})
				continue
			}
			created := parseTime(header["createdAt"])
			if created.IsZero() {
				issues = append(issues, model.Issue{Agent: "dsh", Path: logPath, Error: "invalid createdAt"})
				continue
			}
			version, _ := intField(header["version"])
			if version == 0 && fileVer > 0 {
				version = fileVer
			}
			rel, err := filepath.Rel(root, logPath)
			if err != nil {
				issues = append(issues, model.Issue{Agent: "dsh", Path: logPath, Error: err.Error()})
				continue
			}
			updatedAt := created
			if st, serr := os.Stat(logPath); serr == nil {
				updatedAt = st.ModTime().UTC()
			}
			refs = append(refs, model.SessionRef{
				Agent:         "dsh",
				SourceID:      id,
				SourcePath:    logPath,
				SourceKind:    classifyDSHHeader(header),
				CreatedAt:     created,
				UpdatedAt:     updatedAt,
				Cwd:           cwd,
				FormatVersion: version,
				DSHRelPath:    filepath.ToSlash(rel),
				DSHCompressed: compressed,
				ParentSession: headerParentSession(header, "parentSession", "parent_session"),
				HasParent:     classifyDSHHeader(header) == model.KindFork,
			})
		}
	}
	return refs, issues, skipped
}

func validateDSHHeader(h map[string]any) error {
	if asString(h["type"]) != "session" {
		return fmt.Errorf("not a DSH session header")
	}
	if strings.TrimSpace(asString(h["id"])) == "" {
		return fmt.Errorf("missing session id")
	}
	if strings.TrimSpace(asString(h["cwd"])) == "" {
		return fmt.Errorf("missing cwd")
	}
	if parseTime(h["createdAt"]).IsZero() {
		return fmt.Errorf("invalid or missing createdAt")
	}
	if _, ok := intField(h["version"]); !ok {
		return fmt.Errorf("missing version")
	}
	if _, ok := intField(h["delegationDepth"]); !ok {
		return fmt.Errorf("missing delegationDepth")
	}
	return nil
}

func ScanInventory(piRoot, dshHome string) *model.Inventory {
	return ScanInventoryWithOptions(ScanOptions{
		PiRoot:   piRoot,
		DshHomes: []string{dshHome},
	})
}

type ExtraRoot struct {
	Agent string
	Root  string
}

type ScanOptions struct {
	PiRoot        string
	DshHomes      []string
	ExtraRoots    []ExtraRoot
	ExcludedPaths map[string]bool
}

func ScanInventoryWithOptions(opts ScanOptions) *model.Inventory {
	return DefaultRegistry().DiscoverInventory(opts)
}

func scanInventoryLegacy(opts ScanOptions) *model.Inventory {
	if len(opts.DshHomes) == 0 {
		opts.DshHomes = []string{""}
	}
	var out model.Inventory
	out.PiRoot = opts.PiRoot
	out.DshHome = opts.DshHomes[0]
	out.DshHomes = append([]string(nil), opts.DshHomes...)
	pi, piIssues, piSkipped := scanPiInventory(opts.PiRoot, opts.ExcludedPaths)
	out.Pi = pi
	out.Issues = append(out.Issues, piIssues...)
	out.SkippedBlacklisted += piSkipped
	for _, home := range opts.DshHomes {
		if strings.TrimSpace(home) == "" {
			continue
		}
		dsh, dshIssues, dshSkipped := scanDSHInventory(home, opts.ExcludedPaths)
		out.DSH = append(out.DSH, dsh...)
		out.Issues = append(out.Issues, dshIssues...)
		out.SkippedBlacklisted += dshSkipped
	}
	return &out
}

var _ = time.Time{}
