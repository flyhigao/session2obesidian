package gitsync

import (
	"context"
	"strconv"
	"strings"
)

// RepoState is a read-only view of the local worktree and its relation to the
// configured remote branch. Fetch controls whether remote refs are refreshed.
type RepoState struct {
	Dirty       []string
	Ahead       int
	Behind      int
	HasUpstream bool
	RemoteOK    bool
}

// Inspect checks for unfinished git operations, dirty worktree paths, and
// ahead/behind counts versus the configured remote branch. When fetch is true
// it performs a non-destructive fetch first.
func (p *Publisher) Inspect(ctx context.Context, fetch bool) (RepoState, error) {
	var st RepoState
	if err := p.Check(ctx); err != nil {
		return st, err
	}
	paths, err := p.statusPaths(ctx)
	if err != nil {
		return st, err
	}
	for path := range paths {
		st.Dirty = append(st.Dirty, path)
	}
	sortStrings(st.Dirty)
	if strings.TrimSpace(p.cfg.Remote) == "" {
		return st, nil
	}
	if fetch {
		if err := p.fetch(ctx); err != nil {
			return st, err
		}
	}
	if !p.remoteExists(ctx) {
		return st, nil
	}
	st.HasUpstream = true
	st.RemoteOK = true
	ref := p.remoteRef()
	out, err := p.run(ctx, "rev-list", "--left-right", "--count", ref+"...HEAD")
	if err != nil {
		return st, err
	}
	fields := strings.Fields(out)
	if len(fields) == 2 {
		st.Behind, _ = strconv.Atoi(fields[0])
		st.Ahead, _ = strconv.Atoi(fields[1])
	}
	return st, nil
}
