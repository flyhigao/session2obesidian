package source

import (
	"fmt"
	"sort"
	"strings"

	"github.com/flyhigao/session2obesidian/internal/model"
)

// DiscoverResult is the result of one adapter scanning a source root.
type DiscoverResult struct {
	Refs    []model.SessionRef
	Issues  []model.Issue
	Skipped int
}

// Snapshot is a stable, read-only view of one session source. Adapters must
// never mutate the source while producing it.
type Snapshot struct {
	Ref              model.SessionRef
	Messages         []model.Message
	IgnoredExportIDs []string
}

// Adapter is the extension point for session sources. Built-in Pi/DSH adapters
// use the same contract; additional adapters can be registered at runtime (or
// in embedding tests) without changing the scan/prepare pipeline.
type Adapter interface {
	Agent() string
	Discover(root string, excluded map[string]bool) DiscoverResult
	ReadStable(ref model.SessionRef) (model.RawSession, error)
}

// Registry holds named source adapters.
type Registry struct {
	adapters map[string]Adapter
	order    []string
}

// NewRegistry creates an empty adapter registry.
func NewRegistry() *Registry {
	return &Registry{adapters: map[string]Adapter{}}
}

// DefaultRegistry returns a registry with the built-in Pi and DSH adapters.
func DefaultRegistry() *Registry {
	r := NewRegistry()
	_ = r.Register(piAdapter{})
	_ = r.Register(dshAdapter{})
	return r
}

func (r *Registry) Register(a Adapter) error {
	if a == nil {
		return fmt.Errorf("source adapter is nil")
	}
	name := strings.ToLower(strings.TrimSpace(a.Agent()))
	if name == "" {
		return fmt.Errorf("source adapter has empty agent name")
	}
	if r.adapters == nil {
		r.adapters = map[string]Adapter{}
	}
	if _, exists := r.adapters[name]; exists {
		return fmt.Errorf("source adapter %q already registered", name)
	}
	r.adapters[name] = a
	r.order = append(r.order, name)
	sort.Strings(r.order)
	return nil
}

// Adapter returns a registered adapter.
func (r *Registry) Adapter(agent string) (Adapter, bool) {
	if r == nil {
		return nil, false
	}
	a, ok := r.adapters[strings.ToLower(strings.TrimSpace(agent))]
	return a, ok
}

// Supported returns sorted registered adapter names.
func (r *Registry) Supported() []string {
	if r == nil {
		return nil
	}
	out := append([]string(nil), r.order...)
	sort.Strings(out)
	return out
}

// DiscoverInventory dispatches all configured roots to their adapters. Missing
// or unregistered adapters are reported as non-blocking issues (read-only),
// never silently ignored or allowed to block other sources.
func (r *Registry) DiscoverInventory(opts ScanOptions) *model.Inventory {
	if r == nil {
		r = DefaultRegistry()
	}
	out := &model.Inventory{}
	out.PiRoot = opts.PiRoot
	if len(opts.DshHomes) > 0 {
		out.DshHome = opts.DshHomes[0]
		out.DshHomes = append([]string(nil), opts.DshHomes...)
	}
	discover := func(agent, root string, allowEmpty bool) DiscoverResult {
		if strings.TrimSpace(root) == "" {
			if allowEmpty {
				return DiscoverResult{}
			}
			return DiscoverResult{Issues: []model.Issue{{Agent: agent, Path: root, Error: "source root is empty"}}}
		}
		a, ok := r.Adapter(agent)
		if !ok {
			return DiscoverResult{Issues: []model.Issue{{Agent: agent, Path: root, Error: fmt.Sprintf("unsupported source adapter %q (not verified; skipped read-only)", agent)}}}
		}
		return a.Discover(root, opts.ExcludedPaths)
	}
	if strings.TrimSpace(opts.PiRoot) != "" {
		res := discover("pi", opts.PiRoot, false)
		out.Pi = append(out.Pi, res.Refs...)
		out.Issues = append(out.Issues, res.Issues...)
		out.SkippedBlacklisted += res.Skipped
	}
	homes := opts.DshHomes
	if len(homes) == 0 {
		homes = []string{""}
	}
	for _, home := range homes {
		if strings.TrimSpace(home) == "" {
			continue
		}
		res := discover("dsh", home, true)
		out.DSH = append(out.DSH, res.Refs...)
		out.Issues = append(out.Issues, res.Issues...)
		out.SkippedBlacklisted += res.Skipped
	}
	for _, extra := range opts.ExtraRoots {
		agent := strings.ToLower(strings.TrimSpace(extra.Agent))
		if agent == "" || strings.TrimSpace(extra.Root) == "" {
			continue
		}
		a, ok := r.Adapter(agent)
		if !ok {
			out.Issues = append(out.Issues, model.Issue{Agent: agent, Path: extra.Root, Error: fmt.Sprintf("unsupported source adapter %q (not verified; skipped read-only)", agent)})
			continue
		}
		res := a.Discover(extra.Root, opts.ExcludedPaths)
		for i := range res.Refs {
			if res.Refs[i].Agent == "" {
				res.Refs[i].Agent = agent
			}
		}
		out.Extra = append(out.Extra, res.Refs...)
		out.Issues = append(out.Issues, res.Issues...)
		out.SkippedBlacklisted += res.Skipped
	}
	return out
}

type piAdapter struct{}

func (piAdapter) Agent() string { return "pi" }
func (piAdapter) Discover(root string, excluded map[string]bool) DiscoverResult {
	refs, issues, skipped := scanPiInventory(root, excluded)
	return DiscoverResult{Refs: refs, Issues: issues, Skipped: skipped}
}
func (piAdapter) ReadStable(ref model.SessionRef) (model.RawSession, error) {
	return ParsePi(ref.SourcePath)
}

type dshAdapter struct{}

func (dshAdapter) Agent() string { return "dsh" }
func (dshAdapter) Discover(root string, excluded map[string]bool) DiscoverResult {
	refs, issues, skipped := scanDSHInventory(root, excluded)
	return DiscoverResult{Refs: refs, Issues: issues, Skipped: skipped}
}
func (dshAdapter) ReadStable(ref model.SessionRef) (model.RawSession, error) {
	return ParseDSH(ref.SourcePath)
}
