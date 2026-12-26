package gitsync

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
