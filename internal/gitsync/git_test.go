package gitsync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newSyncRepo(t *testing.T) (repo, remote string, pub *Publisher) {
	t.Helper()
	root := t.TempDir()
	remote = filepath.Join(root, "remote.git")
	repo = filepath.Join(root, "vault")
	if out, err := exec.Command("git", "init", "--bare", "-b", "main", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v: %s", err, out)
	}
	if out, err := exec.Command("git", "init", "-b", "main", repo).CombinedOutput(); err != nil {
		t.Fatalf("init repo: %v: %s", err, out)
	}
	runGit(t, repo, "config", "user.name", "Test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "remote", "add", "origin", remote)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "README.md")
	runGit(t, repo, "commit", "-m", "seed")
	runGit(t, repo, "push", "-u", "origin", "main")
	pub, err := New(Config{Repo: repo, Remote: "origin", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	return repo, remote, pub
}

func writeRepoFile(t *testing.T, repo, rel, content string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSyncDetectsModifiedTrackedManagedFile(t *testing.T) {
	repo, remote, pub := newSyncRepo(t)
	ctx := context.Background()
	managed := "raw-sessions/2026/demo note.md"
	writeRepoFile(t, repo, managed, "v1\n")
	res, err := pub.Sync(ctx, "s2o: first", []string{managed})
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if !res.Committed || !res.Pushed {
		t.Fatalf("first sync result=%+v", res)
	}
	// Modify the tracked file again. Porcelain status for this path starts with
	// a leading space (" M raw-sessions/..."), which must not be trimmed away.
	writeRepoFile(t, repo, managed, "v2\n")
	res, err = pub.Sync(ctx, "s2o: second", []string{managed})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if !res.Committed || !res.Pushed || res.Commit == "" {
		t.Fatalf("second sync result=%+v", res)
	}
	head := runGit(t, repo, "rev-parse", "HEAD")
	remoteHead := runGit(t, remote, "rev-parse", "refs/heads/main")
	if head != remoteHead {
		t.Fatalf("remote not updated: local=%s remote=%s", head, remoteHead)
	}
	if got := runGit(t, repo, "show", "HEAD:"+managed); got != "v2" {
		t.Fatalf("committed content=%q want v2", got)
	}
}

func TestSyncRefusesUnrelatedStagedPath(t *testing.T) {
	repo, remote, pub := newSyncRepo(t)
	ctx := context.Background()
	managed := "raw-sessions/session.md"
	writeRepoFile(t, repo, managed, "note\n")
	writeRepoFile(t, repo, "notes/unmanaged.md", "manual\n")
	runGit(t, repo, "add", "notes/unmanaged.md")
	headBefore := runGit(t, repo, "rev-parse", "HEAD")
	_, err := pub.Sync(ctx, "s2o: test", []string{managed})
	if err == nil || !strings.Contains(err.Error(), "non-managed staged path") {
		t.Fatalf("Sync error=%v, want non-managed staged path", err)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("commit created despite unrelated staged path: head=%s", got)
	}
	if got := runGit(t, remote, "rev-parse", "refs/heads/main"); got != headBefore {
		t.Fatalf("remote changed despite refusal: %s", got)
	}
}

func TestSyncIgnoresUnrelatedUnstagedFile(t *testing.T) {
	repo, _, pub := newSyncRepo(t)
	ctx := context.Background()
	managed := "raw-sessions/session.md"
	writeRepoFile(t, repo, managed, "note\n")
	writeRepoFile(t, repo, "notes/manual.md", "manual\n")
	res, err := pub.Sync(ctx, "s2o: test", []string{managed})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if !res.Committed || !res.Pushed {
		t.Fatalf("Sync result=%+v", res)
	}
	status := runGit(t, repo, "status", "--porcelain")
	untracked := runGit(t, repo, "ls-files", "--others", "--exclude-standard")
	if !strings.Contains(untracked, "notes/manual.md") {
		t.Fatalf("unrelated file should remain untracked, untracked=%q status=%q", untracked, status)
	}
	if strings.Contains(status, managed) {
		t.Fatalf("managed file should be committed, status=%q", status)
	}
}

func TestSyncRejectsNonRegularManagedTarget(t *testing.T) {
	repo, _, pub := newSyncRepo(t)
	managed := "raw-sessions/dir-target.md"
	if err := os.MkdirAll(filepath.Join(repo, filepath.FromSlash(managed)), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := pub.Sync(context.Background(), "s2o: test", []string{managed})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("Sync error=%v, want not a regular file", err)
	}
}

func installHook(t *testing.T, remote, name, script string) {
	t.Helper()
	hookDir := filepath.Join(remote, "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hookDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func countHook(remote string, allowAfter int) string {
	return "#!/bin/sh\n" +
		"count_file=" + filepath.Join(remote, "hook-count") + "\n" +
		"n=0\n" +
		"if [ -f \"$count_file\" ]; then n=$(cat \"$count_file\"); fi\n" +
		"n=$((n+1))\n" +
		"echo \"$n\" > \"$count_file\"\n" +
		"if [ \"$n\" -lt " + itoa(allowAfter) + " ]; then\n" +
		"  echo 'temporary push rejection' >&2\n" +
		"  exit 1\n" +
		"fi\n" +
		"exit 0\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestSyncRetriesRejectedPush(t *testing.T) {
	repo, remote, _ := newSyncRepo(t)
	ctx := context.Background()
	pub, err := New(Config{Repo: repo, Remote: "origin", Branch: "main", RetryLimit: 3, RetryBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	installHook(t, remote, "pre-receive", countHook(remote, 2))
	managed := "raw-sessions/retry.md"
	writeRepoFile(t, repo, managed, "first\n")
	res, err := pub.SyncWithOptions(ctx, SyncOptions{Message: "s2o: retry", ManagedPaths: []string{managed}, TxnMarker: "txn-1"})
	if err != nil {
		t.Fatalf("SyncWithOptions: %v", err)
	}
	if !res.Committed || !res.Pushed || res.Attempts != 2 {
		t.Fatalf("retry result=%+v, want pushed on attempt 2", res)
	}
	head := runGit(t, repo, "rev-parse", "HEAD")
	if got := runGit(t, remote, "rev-parse", "refs/heads/main"); got != head {
		t.Fatalf("remote not updated after retry: remote=%s local=%s", got, head)
	}
	if got := runGit(t, repo, "status", "--porcelain"); got != "" {
		t.Fatalf("worktree not clean after retry: %q", got)
	}
}

func TestSyncRetryLimitRetainsLocalCommit(t *testing.T) {
	repo, remote, _ := newSyncRepo(t)
	ctx := context.Background()
	pub, err := New(Config{Repo: repo, Remote: "origin", Branch: "main", RetryLimit: 2, RetryBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	installHook(t, remote, "pre-receive", "#!/bin/sh\necho 'always reject' >&2\nexit 1\n")
	remoteBefore := runGit(t, remote, "rev-parse", "refs/heads/main")
	managed := "raw-sessions/fail.md"
	writeRepoFile(t, repo, managed, "local data\n")
	res, err := pub.SyncWithOptions(ctx, SyncOptions{Message: "s2o: fail", ManagedPaths: []string{managed}, TxnMarker: "txn-2"})
	if !errors.Is(err, ErrRetryExhausted) {
		t.Fatalf("Sync error=%v, want ErrRetryExhausted", err)
	}
	if !res.Committed || res.Pushed || res.Attempts != 2 || res.Commit == "" {
		t.Fatalf("exhausted result=%+v", res)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != res.Commit {
		t.Fatalf("local commit changed: head=%s res=%s", got, res.Commit)
	}
	if got := runGit(t, remote, "rev-parse", "refs/heads/main"); got != remoteBefore {
		t.Fatalf("remote changed after failed retries: %s -> %s", remoteBefore, got)
	}
	if got := runGit(t, repo, "show", "HEAD:"+managed); got != "local data" {
		t.Fatalf("local commit content=%q", got)
	}
	if got := runGit(t, repo, "status", "--porcelain"); got != "" {
		t.Fatalf("worktree dirty after retained commit: %q", got)
	}
}

func TestSyncRejectsOverlappingAutoRebase(t *testing.T) {
	repo, remote, _ := newSyncRepo(t)
	ctx := context.Background()
	pub, err := New(Config{Repo: repo, Remote: "origin", Branch: "main", RetryLimit: 2, RetryBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	managed := "raw-sessions/shared.md"
	writeRepoFile(t, repo, managed, "v1\n")
	if res, err := pub.SyncWithOptions(ctx, SyncOptions{Message: "s2o: base", ManagedPaths: []string{managed}, TxnMarker: "txn-base"}); err != nil || !res.Pushed {
		t.Fatalf("base sync res=%+v err=%v", res, err)
	}
	// Local unpublished S2O commit.
	writeRepoFile(t, repo, managed, "local v2\n")
	runGit(t, repo, "add", managed)
	runGit(t, repo, "commit", "-m", "s2o: local\n\nS2O-Txn: txn-local")
	localCommit := runGit(t, repo, "rev-parse", "HEAD")
	// Peer publishes a conflicting edit to the same path.
	peer := filepath.Join(t.TempDir(), "peer")
	if out, err := exec.Command("git", "clone", remote, peer).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	runGit(t, peer, "config", "user.name", "Peer")
	runGit(t, peer, "config", "user.email", "peer@example.com")
	writeRepoFile(t, peer, managed, "remote v2\n")
	runGit(t, peer, "add", managed)
	runGit(t, peer, "commit", "-m", "peer edit")
	runGit(t, peer, "push", "origin", "main")
	remoteHead := runGit(t, remote, "rev-parse", "refs/heads/main")

	res, err := pub.SyncWithOptions(ctx, SyncOptions{Message: "s2o: retry", ManagedPaths: []string{managed}, TxnMarker: "txn-next"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Sync error=%v, want ErrConflict", err)
	}
	if res.Pushed {
		t.Fatalf("conflicting sync reported pushed: %+v", res)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != localCommit {
		t.Fatalf("local commit rewritten on conflict: %s -> %s", localCommit, got)
	}
	if got := runGit(t, remote, "rev-parse", "refs/heads/main"); got != remoteHead {
		t.Fatalf("remote changed on conflict: %s -> %s", remoteHead, got)
	}
	if got := runGit(t, repo, "show", "HEAD:"+managed); got != "local v2" {
		t.Fatalf("local content lost on conflict: %q", got)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "rebase-merge")); !os.IsNotExist(err) {
		t.Fatalf("rebase left in progress after conflict")
	}
}

func TestSyncRejectsUnknownUnpublishedCommit(t *testing.T) {
	repo, remote, _ := newSyncRepo(t)
	ctx := context.Background()
	pub, err := New(Config{Repo: repo, Remote: "origin", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	managed := "raw-sessions/unknown.md"
	writeRepoFile(t, repo, managed, "v1\n")
	if res, err := pub.SyncWithOptions(ctx, SyncOptions{Message: "s2o: base", ManagedPaths: []string{managed}, TxnMarker: "txn-base"}); err != nil || !res.Pushed {
		t.Fatalf("base sync res=%+v err=%v", res, err)
	}
	writeRepoFile(t, repo, managed, "local manual\n")
	runGit(t, repo, "add", managed)
	runGit(t, repo, "commit", "-m", "manual commit without marker")
	localHead := runGit(t, repo, "rev-parse", "HEAD")
	peer := filepath.Join(t.TempDir(), "peer")
	if out, err := exec.Command("git", "clone", remote, peer).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	runGit(t, peer, "config", "user.name", "Peer")
	runGit(t, peer, "config", "user.email", "peer@example.com")
	writeRepoFile(t, peer, "peer-note.md", "peer\n")
	runGit(t, peer, "add", "peer-note.md")
	runGit(t, peer, "commit", "-m", "peer note")
	runGit(t, peer, "push", "origin", "main")
	_, err = pub.SyncWithOptions(ctx, SyncOptions{Message: "s2o: retry", ManagedPaths: []string{managed}, TxnMarker: "txn-next"})
	if !errors.Is(err, ErrUnknownCommit) {
		t.Fatalf("Sync error=%v, want ErrUnknownCommit", err)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != localHead {
		t.Fatalf("local manual commit changed: %s -> %s", localHead, got)
	}
}
