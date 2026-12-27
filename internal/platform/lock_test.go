package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquireFileLockExclusiveAndRelease(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "s2o.lock")
	l1, err := AcquireFileLock(path)
	if err != nil {
		t.Fatalf("AcquireFileLock: %v", err)
	}
	if l1.Path() != path {
		t.Fatalf("Path=%q want %q", l1.Path(), path)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "pid=") || !strings.Contains(string(body), "started=") {
		t.Fatalf("lock metadata missing: %q", body)
	}
	if _, err := AcquireFileLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock err=%v want ErrLocked", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := l1.Release(); err != nil {
		t.Fatalf("second Release: %v", err)
	}
	l2, err := AcquireFileLock(path)
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatal(err)
	}
	if (*FileLock)(nil).Path() != "" {
		t.Fatal("nil lock Path should be empty")
	}
}

func TestCloneLockPathAndTaskLocks(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	vault := filepath.Join(root, "vault")
	if err := os.MkdirAll(filepath.Join(vault, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cloneLock, ok := CloneLockPath(vault)
	if !ok || cloneLock != filepath.Join(vault, ".git", "s2o.lock") {
		t.Fatalf("CloneLockPath=%q,%v", cloneLock, ok)
	}
	paths := LockPaths(stateDir, vault)
	if len(paths) != 2 {
		t.Fatalf("LockPaths=%v", paths)
	}
	if _, ok := CloneLockPath(filepath.Join(root, "missing")); ok {
		t.Fatal("missing .git should not yield a lock path")
	}

	locks, err := AcquireTaskLocks(stateDir, vault)
	if err != nil {
		t.Fatalf("AcquireTaskLocks: %v", err)
	}
	if len(locks.Paths()) != 2 {
		t.Fatalf("acquired paths=%v", locks.Paths())
	}
	if _, err := AcquireTaskLocks(stateDir, vault); !errors.Is(err, ErrLocked) {
		t.Fatalf("second AcquireTaskLocks err=%v want ErrLocked", err)
	}
	if err := locks.Release(); err != nil {
		t.Fatal(err)
	}
	if err := locks.Release(); err != nil {
		t.Fatal(err)
	}
	locks2, err := AcquireTaskLocks(stateDir, vault)
	if err != nil {
		t.Fatalf("re-acquire task locks: %v", err)
	}
	_ = locks2.Release()
}

func TestTaskLockFailureReleasesEarlierLocks(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	vault := filepath.Join(root, "vault")
	if err := os.MkdirAll(filepath.Join(vault, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	held, err := AcquireFileLock(filepath.Join(vault, ".git", "s2o.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	if _, err := AcquireTaskLocks(stateDir, vault); !errors.Is(err, ErrLocked) {
		t.Fatalf("AcquireTaskLocks err=%v want ErrLocked", err)
	}
	// The state lock acquired first during the failed task attempt must have
	// been released, otherwise no later task could start.
	stateLock, err := AcquireFileLock(filepath.Join(stateDir, "s2o.lock"))
	if err != nil {
		t.Fatalf("state lock leaked after failed task acquire: %v", err)
	}
	_ = stateLock.Release()
}

func TestCloneLockPathWorktreeGitFile(t *testing.T) {
	root := t.TempDir()
	vault := filepath.Join(root, "vault")
	realGit := filepath.Join(root, "real.git")
	if err := os.MkdirAll(vault, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, ".git"), []byte("gitdir: ../real.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := CloneLockPath(vault)
	if !ok || got != filepath.Join(realGit, "s2o.lock") {
		t.Fatalf("CloneLockPath=%q,%v", got, ok)
	}
	if err := os.WriteFile(filepath.Join(vault, ".git"), []byte("not a gitdir\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := CloneLockPath(vault); ok {
		t.Fatal("invalid .git file should not yield a lock path")
	}
	if _, ok := CloneLockPath(""); ok {
		t.Fatal("empty repo should not yield a lock path")
	}
}
