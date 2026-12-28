package gitsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	ErrAuth           = errors.New("git authentication failed")
	ErrConflict       = errors.New("git conflict requires manual resolution")
	ErrUnknownCommit  = errors.New("git contains unknown unpublished commits")
	ErrRetryExhausted = errors.New("git push retries exhausted")
	ErrRemoteState    = errors.New("remote repository fails ownership validation")
)

type Config struct {
	Repo           string
	Remote         string
	Branch         string
	UserName       string
	UserEmail      string
	RetryLimit     int
	RetryBackoff   time.Duration
	BeforePush     func(attempt int, commit string)
	ValidateRemote func(ctx context.Context, revision string) error
}

type SyncOptions struct {
	Message      string
	ManagedPaths []string
	TxnMarker    string
}

type Result struct {
	Commit    string
	Committed bool
	Pushed    bool
	Pulled    bool
	Rebased   bool
	Attempts  int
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

func (p *Publisher) fetchRaw(ctx context.Context) error {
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

// fetch downloads the configured remote branch, then validates the complete
// remote state before any local reconciliation or push decision.
func (p *Publisher) fetch(ctx context.Context) error {
	if err := p.fetchRaw(ctx); err != nil {
		return err
	}
	if !p.remoteExists(ctx) || p.cfg.ValidateRemote == nil {
		return nil
	}
	rev, err := p.run(ctx, "rev-parse", p.remoteRef())
	if err != nil {
		return err
	}
	if err := p.cfg.ValidateRemote(ctx, strings.TrimSpace(rev)); err != nil {
		return fmt.Errorf("%w: %v", ErrRemoteState, err)
	}
	return nil
}

// Head returns the local current commit.
func (p *Publisher) Head(ctx context.Context) (string, error) {
	v, err := p.run(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(v), err
}

// RemoteHead fetches and returns the remote branch revision.
func (p *Publisher) RemoteHead(ctx context.Context) (string, bool, error) {
	if err := p.fetch(ctx); err != nil {
		return "", false, err
	}
	if !p.remoteExists(ctx) {
		return "", false, nil
	}
	rev, err := p.run(ctx, "rev-parse", p.remoteRef())
	if err != nil {
		return "", false, err
	}
	return strings.TrimSpace(rev), true, nil
}

// RemoteContains refreshes the remote ref and reports whether commit was
// successfully published to the configured remote branch.
func (p *Publisher) RemoteContains(ctx context.Context, commit string) (bool, error) {
	if strings.TrimSpace(commit) == "" {
		return false, nil
	}
	if err := p.fetch(ctx); err != nil {
		return false, err
	}
	if !p.remoteExists(ctx) {
		return false, nil
	}
	return p.isAncestor(ctx, commit, p.remoteRef())
}

// ShowFile reads a regular blob from a revision.
func (p *Publisher) ShowFile(ctx context.Context, revision, path string) ([]byte, error) {
	clean := filepath.ToSlash(filepath.Clean(path))
	if path == "" || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return nil, fmt.Errorf("git: invalid blob path %q", path)
	}
	return p.runRaw(ctx, "show", revision+":"+clean)
}

// ListFiles lists files under prefix at a revision.
func (p *Publisher) ListFiles(ctx context.Context, revision, prefix string) ([]string, error) {
	args := []string{"ls-tree", "-r", "--name-only", "-z", revision}
	if prefix != "" {
		args = append(args, "--", prefix)
	}
	raw, err := p.runRaw(ctx, args...)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, tok := range strings.Split(string(raw), "\x00") {
		if tok != "" {
			out = append(out, filepath.ToSlash(tok))
		}
	}
	return out, nil
}

// FindTxnCommit returns the newest commit on any local/remote-tracking ref
// whose message contains the exact transaction marker line.
func (p *Publisher) FindTxnCommit(ctx context.Context, marker string) (string, error) {
	if strings.TrimSpace(marker) == "" {
		return "", nil
	}
	raw, err := p.runRaw(ctx, "log", "--all", "--format=%H%x00%B%x00", "--fixed-strings", "--grep=S2O-Txn: "+marker)
	if err != nil {
		return "", nil
	}
	parts := strings.Split(string(raw), "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		rev := strings.TrimSpace(parts[i])
		body := parts[i+1]
		for _, line := range strings.Split(body, "\n") {
			if strings.TrimSpace(line) == "S2O-Txn: "+marker {
				return rev, nil
			}
		}
	}
	return "", nil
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

func (p *Publisher) validateAllowed(managedPaths []string) (map[string]bool, error) {
	allowed := map[string]bool{}
	for _, mp := range managedPaths {
		mp = filepath.ToSlash(strings.TrimSpace(mp))
		if mp == "" {
			continue
		}
		clean := filepath.Clean(mp)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, fmt.Errorf("git: managed path escapes repository: %s", mp)
		}
		allowed[filepath.ToSlash(clean)] = true
	}
	return allowed, nil
}

func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, needle := range []string{"authentication failed", "permission denied", "could not read username", "repository not found", "access denied", "http 401", "http 403", "returned error: 401", "returned error: 403"} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func (p *Publisher) changedPaths(ctx context.Context, a, b string) ([]string, error) {
	raw, err := p.runRaw(ctx, "diff", "--name-only", "-z", a+".."+b)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, tok := range strings.Split(string(raw), "\x00") {
		if tok != "" {
			out = append(out, filepath.ToSlash(tok))
		}
	}
	return out, nil
}

func (p *Publisher) commitOwned(ctx context.Context, rev string) (bool, error) {
	msg, err := p.run(ctx, "log", "-1", "--format=%B", rev)
	if err != nil {
		return false, err
	}
	return strings.Contains(msg, "S2O-Txn:"), nil
}

func (p *Publisher) rebaseInProgress(ctx context.Context) bool {
	out, err := p.run(ctx, "rev-parse", "--git-dir")
	if err != nil {
		return false
	}
	gd := strings.TrimSpace(out)
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(p.cfg.Repo, gd)
	}
	for _, m := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gd, m)); err == nil {
			return true
		}
	}
	return false
}

// reconcileRemote compares local HEAD with the fetched remote branch. It only
// fast-forwards or rebases unpublished commits carrying the S2O-Txn marker,
// and refuses overlapping path changes rather than auto-resolving conflicts.
func (p *Publisher) reconcileRemote(ctx context.Context, allowed map[string]bool, res *Result) (bool, error) {
	if !p.remoteExists(ctx) {
		return true, nil
	}
	ref := p.remoteRef()
	head, err := p.run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	head = strings.TrimSpace(head)
	remote, err := p.run(ctx, "rev-parse", ref)
	if err != nil {
		return false, err
	}
	remote = strings.TrimSpace(remote)
	res.Commit = head
	if head == remote {
		res.Message += "; already up to date with remote"
		return false, nil
	}
	headBehind, err := p.isAncestor(ctx, head, ref)
	if err != nil {
		return false, err
	}
	if headBehind {
		if _, err := p.run(ctx, "merge", "--ff-only", ref); err != nil {
			return false, fmt.Errorf("git: local branch cannot fast-forward to remote; resolve manually: %w", err)
		}
		res.Pulled = true
		res.Message += "; fast-forwarded from remote"
		if nh, e := p.run(ctx, "rev-parse", "HEAD"); e == nil {
			res.Commit = strings.TrimSpace(nh)
		}
		return false, nil
	}
	remoteBehind, err := p.isAncestor(ctx, ref, "HEAD")
	if err != nil {
		return false, err
	}
	if remoteBehind {
		return true, nil
	}
	// Diverged histories. Only unpushed commits created by this tool may be
	// rebased, and only when remote changes do not touch any of their paths.
	rawLocal, err := p.runRaw(ctx, "rev-list", ref+"..HEAD")
	if err != nil {
		return false, err
	}
	for _, rev := range strings.Fields(string(rawLocal)) {
		owned, oerr := p.commitOwned(ctx, rev)
		if oerr != nil {
			return false, oerr
		}
		if !owned {
			return false, fmt.Errorf("%w: commit %s has no S2O-Txn marker", ErrUnknownCommit, rev)
		}
	}
	base, err := p.run(ctx, "merge-base", "HEAD", ref)
	if err != nil {
		return false, err
	}
	base = strings.TrimSpace(base)
	localPaths, err := p.changedPaths(ctx, base, head)
	if err != nil {
		return false, err
	}
	remotePaths, err := p.changedPaths(ctx, base, remote)
	if err != nil {
		return false, err
	}
	localSet := map[string]bool{}
	for _, lp := range localPaths {
		localSet[filepath.ToSlash(lp)] = true
		if len(allowed) > 0 && !allowed[filepath.ToSlash(lp)] {
			return false, fmt.Errorf("git: unpublished commit changes non-managed path %s", lp)
		}
	}
	for _, rp := range remotePaths {
		if localSet[filepath.ToSlash(rp)] {
			return false, fmt.Errorf("%w: local and remote both changed %s", ErrConflict, rp)
		}
	}
	if _, err := p.run(ctx, "rebase", ref); err != nil {
		if p.rebaseInProgress(ctx) {
			if _, aerr := p.run(ctx, "rebase", "--abort"); aerr != nil {
				return false, fmt.Errorf("%w: rebase failed and abort failed; original commits retained: %v", ErrConflict, aerr)
			}
		}
		return false, fmt.Errorf("%w: automatic rebase failed: %v", ErrConflict, err)
	}
	head, err = p.run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return false, err
	}
	res.Commit = strings.TrimSpace(head)
	res.Rebased = true
	res.Message += "; rebased unpublished commits onto remote"
	return true, nil
}

// SyncWithOptions stages only managedPaths, commits with an optional S2O-Txn
// marker, reconciles remote advancement (fast-forward or safe rebase of own
// unpublished commits), and pushes with bounded retries. It never force-pushes,
// resets, merges diverged content, or stages unmanaged paths.
func (p *Publisher) SyncWithOptions(ctx context.Context, opts SyncOptions) (Result, error) {
	var res Result
	if err := p.Check(ctx); err != nil {
		return res, err
	}
	allowed, err := p.validateAllowed(opts.ManagedPaths)
	if err != nil {
		return res, err
	}
	// Pre-existing staged paths outside the authorized set are never committed.
	stagedRaw, err := p.runRaw(ctx, "diff", "--cached", "--name-only", "-z")
	if err != nil {
		return res, err
	}
	for _, line := range strings.Split(string(stagedRaw), "\x00") {
		if line == "" {
			continue
		}
		if !allowed[filepath.ToSlash(line)] {
			return res, fmt.Errorf("git: refusing to commit non-managed staged path %s", line)
		}
	}
	status, err := p.statusPaths(ctx)
	if err != nil {
		return res, err
	}
	for path, xy := range status {
		if strings.ContainsAny(xy, "U") {
			return res, fmt.Errorf("%w: unresolved conflict in %s", ErrConflict, path)
		}
		if xy == "??" {
			continue // untracked manual files are left untouched
		}
		if !allowed[path] {
			return res, fmt.Errorf("%w: unmanaged worktree change at %s", ErrConflict, path)
		}
		if strings.Contains(xy, "D") {
			return res, fmt.Errorf("%w: managed path %s was deleted manually", ErrConflict, path)
		}
	}
	// Stage only authorized regular files that exist. Never auto-delete notes.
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
	sortStrings(stage)
	if len(stage) > 0 {
		args := append([]string{"--literal-pathspecs", "add", "--"}, stage...)
		if _, err := p.run(ctx, args...); err != nil {
			return res, err
		}
	}
	stagedRaw, err = p.runRaw(ctx, "diff", "--cached", "--name-only", "-z")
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
		message := strings.TrimSpace(opts.Message)
		if message == "" {
			message = "s2o: sync session notes"
		}
		if opts.TxnMarker != "" {
			message += "\n\nS2O-Txn: " + opts.TxnMarker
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
		// Verify the commit tree contains only authorized managed paths.
		committedPaths, err := p.changedPaths(ctx, "HEAD^", "HEAD")
		if err != nil {
			return res, err
		}
		for _, cp := range committedPaths {
			if !allowed[filepath.ToSlash(cp)] {
				return res, fmt.Errorf("git: commit contains non-managed path %s", cp)
			}
		}
	}
	head, err := p.run(ctx, "rev-parse", "HEAD")
	if err != nil {
		return res, err
	}
	res.Commit = strings.TrimSpace(head)

	if err := p.fetch(ctx); err != nil {
		if errors.Is(err, ErrRemoteState) {
			return res, err
		}
		return res, fmt.Errorf("git fetch failed (local commit retained: %s): %w", res.Commit, err)
	}
	needPush, err := p.reconcileRemote(ctx, allowed, &res)
	if err != nil {
		return res, err
	}
	if !needPush {
		return res, nil
	}
	limit := p.cfg.RetryLimit
	if limit <= 0 {
		limit = 3
	}
	backoff := p.cfg.RetryBackoff
	if backoff <= 0 {
		backoff = 100 * time.Millisecond
	}
	var lastErr error
	for attempt := 1; attempt <= limit; attempt++ {
		res.Attempts = attempt
		head, _ = p.run(ctx, "rev-parse", "HEAD")
		res.Commit = strings.TrimSpace(head)
		if p.cfg.BeforePush != nil {
			p.cfg.BeforePush(attempt, res.Commit)
		}
		pushSpec := "HEAD:refs/heads/" + p.cfg.Branch
		_, pushErr := p.run(ctx, "push", p.cfg.Remote, pushSpec)
		if pushErr == nil {
			// Confirm the commit is actually reachable on the remote branch.
			if ferr := p.fetch(ctx); ferr == nil {
				if ok, aerr := p.isAncestor(ctx, "HEAD", p.remoteRef()); aerr == nil && ok {
					res.Pushed = true
					res.Message += "; pushed to " + p.cfg.Remote + "/" + p.cfg.Branch
					return res, nil
				}
			}
			lastErr = errors.New("push succeeded but remote confirmation failed")
		} else {
			lastErr = pushErr
			if isAuthError(pushErr) {
				return res, fmt.Errorf("%w: %v", ErrAuth, pushErr)
			}
			// A lost push response may still have updated the remote. Fetch and
			// check reachability before regenerating or retrying a commit.
			if ferr := p.fetch(ctx); ferr == nil {
				if ok, aerr := p.isAncestor(ctx, "HEAD", p.remoteRef()); aerr == nil && ok {
					res.Pushed = true
					res.Message += "; pushed to " + p.cfg.Remote + "/" + p.cfg.Branch + " (confirmed after ambiguous response)"
					return res, nil
				}
			}
		}
		if attempt == limit {
			break
		}
		if ferr := p.fetch(ctx); ferr != nil {
			if errors.Is(ferr, ErrRemoteState) {
				return res, ferr
			}
			lastErr = ferr
		} else if need, rerr := p.reconcileRemote(ctx, allowed, &res); rerr != nil {
			return res, rerr
		} else if !need {
			return res, nil
		}
		delay := backoff * time.Duration(attempt)
		jitter := 0.5 + rand.Float64()*0.5
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(time.Duration(float64(delay) * jitter)):
		}
	}
	return res, fmt.Errorf("%w (local commit retained: %s): %v", ErrRetryExhausted, res.Commit, lastErr)
}

// Sync is the default single-shot wrapper for callers without transaction markers.
func (p *Publisher) Sync(ctx context.Context, message string, managedPaths []string) (Result, error) {
	return p.SyncWithOptions(ctx, SyncOptions{Message: message, ManagedPaths: managedPaths})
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
