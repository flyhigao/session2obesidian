package gitsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type Config struct {
	Repo      string
	Remote    string
	Branch    string
	UserName  string
	UserEmail string
}

type Result struct {
	Commit    string
	Committed bool
	Pushed    bool
	Pulled    bool
	Message   string
}

type Publisher struct {
	cfg Config
}

var credentialURLRe = regexp.MustCompile(`://[^/@\s]+@`)

func scrub(s string) string {
	return credentialURLRe.ReplaceAllString(s, "://***@")
}

func New(cfg Config) (*Publisher, error) {
	if cfg.Repo == "" || !filepath.IsAbs(cfg.Repo) {
		return nil, errors.New("git: repo path must be absolute")
	}
	cfg.Repo = filepath.Clean(cfg.Repo)
	if cfg.Remote == "" {
		cfg.Remote = "origin"
	}
	if cfg.Branch == "" {
		cfg.Branch = "main"
	}
	return &Publisher{cfg: cfg}, nil
}

func (p *Publisher) runRaw(ctx context.Context, args ...string) ([]byte, error) {
	full := append([]string{"-C", p.cfg.Repo, "-c", "core.quotepath=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	env := os.Environ()
	env = append(env, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		return out.Bytes(), fmt.Errorf("git %s: %w: %s", args[0], err, scrub(strings.TrimSpace(out.String())))
	}
	return out.Bytes(), nil
}

func (p *Publisher) run(ctx context.Context, args ...string) (string, error) {
	out, err := p.runRaw(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

func (p *Publisher) gitRoot(ctx context.Context) (string, error) {
	out, err := p.run(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("git: %s is not a git repository: %w", p.cfg.Repo, err)
	}
	root := filepath.Clean(strings.TrimSpace(out))
	// Compare resolved paths to handle symlinked temp directories.
	r1, e1 := filepath.EvalSymlinks(root)
	r2, e2 := filepath.EvalSymlinks(p.cfg.Repo)
	if e1 == nil && e2 == nil {
		if r1 != r2 {
			return "", fmt.Errorf("git: repo %s is not the repository root (%s)", p.cfg.Repo, root)
		}
	} else if root != p.cfg.Repo {
		return "", fmt.Errorf("git: repo %s is not the repository root (%s)", p.cfg.Repo, root)
	}
	return root, nil
}

func (p *Publisher) Check(ctx context.Context) error {
	if _, err := p.gitRoot(ctx); err != nil {
		return err
	}
	gitDir, err := p.run(ctx, "rev-parse", "--git-dir")
	if err != nil {
		return err
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(p.cfg.Repo, gitDir)
	}
	for _, marker := range []string{"rebase-merge", "rebase-apply", "MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		if _, err := os.Stat(filepath.Join(gitDir, marker)); err == nil {
			return fmt.Errorf("git: unfinished operation present (%s); resolve it manually before syncing", marker)
		}
	}
	if p.cfg.Remote != "" && !looksLikeRemote(p.cfg.Remote) {
		if _, err := p.run(ctx, "remote", "get-url", p.cfg.Remote); err != nil {
			return fmt.Errorf("git: remote %q is not configured", p.cfg.Remote)
		}
	}
	if _, err := p.run(ctx, "rev-parse", "--verify", "HEAD"); err != nil {
		return fmt.Errorf("git: repository has no commits yet: %w", err)
	}
	return nil
}

func looksLikeRemote(s string) bool {
	return strings.Contains(s, "://") || strings.Contains(s, "@") || filepath.IsAbs(s) || strings.HasPrefix(s, ".")
}

func (p *Publisher) remoteRef() string {
	if looksLikeRemote(p.cfg.Remote) {
		return "refs/s2o-remote/" + p.cfg.Branch
	}
	return "refs/remotes/" + p.cfg.Remote + "/" + p.cfg.Branch
}

func (p *Publisher) fetch(ctx context.Context) error {
	ref := p.remoteRef()
	if looksLikeRemote(p.cfg.Remote) {
		_, err := p.run(ctx, "fetch", "--no-tags", p.cfg.Remote, "refs/heads/"+p.cfg.Branch+":"+ref)
		if err != nil {
			// Empty remote branch.
			out, lerr := p.run(ctx, "ls-remote", "--heads", p.cfg.Remote, p.cfg.Branch)
			if lerr == nil && strings.TrimSpace(out) == "" {
				return nil
			}
			return err
		}
		return nil
	}
	_, err := p.run(ctx, "fetch", "--no-tags", p.cfg.Remote, "refs/heads/"+p.cfg.Branch+":"+ref)
	if err != nil {
		out, lerr := p.run(ctx, "ls-remote", "--heads", p.cfg.Remote, p.cfg.Branch)
		if lerr == nil && strings.TrimSpace(out) == "" {
			return nil
		}
		return err
	}
	return nil
}

func (p *Publisher) remoteExists(ctx context.Context) bool {
	_, err := p.run(ctx, "rev-parse", "--verify", p.remoteRef())
	return err == nil
}

func (p *Publisher) isAncestor(ctx context.Context, a, b string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", p.cfg.Repo, "merge-base", "--is-ancestor", a, b)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base: %w: %s", err, scrub(strings.TrimSpace(out.String())))
}

func (p *Publisher) statusPaths(ctx context.Context) (map[string]string, error) {
	raw, err := p.runRaw(ctx, "status", "--porcelain", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	if len(raw) == 0 {
		return entries, nil
	}
	tokens := strings.Split(string(raw), "\x00")
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "" {
			continue
		}
		if len(tok) < 4 {
			return nil, fmt.Errorf("git: unexpected status entry")
		}
		xy := tok[:2]
		path := tok[3:]
		entries[filepath.ToSlash(path)] = xy
		if xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C' {
			if i+1 < len(tokens) {
				i++
				entries[filepath.ToSlash(tokens[i])] = xy
			}
		}
	}
	return entries, nil
}

// Sync stages only managedPaths, commits if needed, fetches and fast-forwards
// or pushes. It never force-pushes, rebases, resets, or merges diverged histories.
func (p *Publisher) Sync(ctx context.Context, message string, managedPaths []string) (Result, error) {
	var res Result
	if err := p.Check(ctx); err != nil {
		return res, err
	}
	allowed := map[string]bool{}
	for _, mp := range managedPaths {
		mp = filepath.ToSlash(strings.TrimSpace(mp))
		if mp == "" {
			continue
		}
		clean := filepath.Clean(mp)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return res, fmt.Errorf("git: managed path escapes repository: %s", mp)
		}
		allowed[filepath.ToSlash(clean)] = true
	}
	status, err := p.statusPaths(ctx)
	if err != nil {
		return res, err
	}
	for path, xy := range status {
		if strings.ContainsAny(xy, "U") {
			return res, fmt.Errorf("git: unresolved conflict in %s; resolve manually", path)
		}
	}
	// Stage only paths that exist (never auto-delete notes).
	var stage []string
	for path := range allowed {
		mode, statErr := os.Lstat(filepath.Join(p.cfg.Repo, filepath.FromSlash(path)))
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return res, statErr
		}
		if mode.Mode()&os.ModeSymlink != 0 {
			return res, fmt.Errorf("git: managed path %s is a symlink", path)
		}
		if !mode.Mode().IsRegular() {
			return res, fmt.Errorf("git: managed path %s is not a regular file", path)
		}
		stage = append(stage, path)
	}
	// Deterministic ordering for tests and readable logs.
	sortStrings(stage)
	if len(stage) > 0 {
		args := append([]string{"--literal-pathspecs", "add", "--"}, stage...)
		if _, err := p.run(ctx, args...); err != nil {
			return res, err
		}
	}
	stagedRaw, err := p.runRaw(ctx, "diff", "--cached", "--name-only", "-z")
	if err != nil {
		return res, err
	}
	stagedCount := 0
	for _, line := range strings.Split(string(stagedRaw), "\x00") {
		if line == "" {
			continue
		}
		stagedCount++
		if !allowed[filepath.ToSlash(line)] {
			return res, fmt.Errorf("git: refusing to commit non-managed staged path %s", line)
		}
	}
	if stagedCount == 0 {
		res.Message = "no note changes to commit"
	} else {
		if message == "" {
			message = "s2o: sync session notes"
		}
		commitArgs := []string{}
		if p.cfg.UserName != "" && p.cfg.UserEmail != "" {
			commitArgs = append(commitArgs, "-c", "user.name="+p.cfg.UserName, "-c", "user.email="+p.cfg.UserEmail)
		}
		commitArgs = append(commitArgs, "commit", "-m", message)
		if _, err := p.run(ctx, commitArgs...); err != nil {
			return res, err
		}
		head, err := p.run(ctx, "rev-parse", "HEAD")
		if err != nil {
			return res, err
		}
		res.Commit = strings.TrimSpace(head)
		res.Committed = true
		res.Message = "committed " + res.Commit
	}
	head, err := p.run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return res, err
	}
	res.Commit = strings.TrimSpace(head)

	if err := p.fetch(ctx); err != nil {
		return res, fmt.Errorf("git fetch failed (local commit retained: %s): %w", res.Commit, err)
	}
	if p.remoteExists(ctx) {
		remoteRef := p.remoteRef()
		headBehind, err := p.isAncestor(ctx, "HEAD", remoteRef)
		if err != nil {
			return res, err
		}
		remoteBehind, err := p.isAncestor(ctx, remoteRef, "HEAD")
		if err != nil {
			return res, err
		}
		switch {
		case headBehind && remoteBehind:
			// equal
			res.Message += "; already up to date with remote"
			return res, nil
		case headBehind:
			// local is behind: fast-forward only
			if _, err := p.run(ctx, "merge", "--ff-only", remoteRef); err != nil {
				return res, fmt.Errorf("git: local branch cannot fast-forward to remote; resolve manually: %w", err)
			}
			res.Pulled = true
			res.Message += "; fast-forwarded from remote"
			return res, nil
		case remoteBehind:
			// local is ahead: push below
		default:
			return res, fmt.Errorf("git: local and remote have diverged; resolve manually (no automatic rebase or force push)")
		}
	}
	pushSpec := "HEAD:refs/heads/" + p.cfg.Branch
	if looksLikeRemote(p.cfg.Remote) {
		if _, err := p.run(ctx, "push", p.cfg.Remote, pushSpec); err != nil {
			return res, fmt.Errorf("git push failed (local commit retained: %s): %w", res.Commit, err)
		}
	} else {
		if _, err := p.run(ctx, "push", p.cfg.Remote, pushSpec); err != nil {
			return res, fmt.Errorf("git push failed (local commit retained: %s): %w", res.Commit, err)
		}
	}
	res.Pushed = true
	res.Message += "; pushed to " + p.cfg.Remote + "/" + p.cfg.Branch
	return res, nil
}

func sortStrings(s []string) {
	for i := 0; i < len(s); i++ {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
}
