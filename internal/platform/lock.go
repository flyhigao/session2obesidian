package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrLocked is returned when another s2o task already holds a required lock.
var ErrLocked = errors.New("another s2o task holds the lock")

// FileLock is an advisory operating-system lock held on a lock file.
type FileLock struct {
	f    *os.File
	path string
}

// AcquireFileLock opens path, takes a non-blocking exclusive OS lock, and
// records the owning process metadata. The lock is released by Release or when
// the process exits.
func AcquireFileLock(path string) (*FileLock, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	abs = filepath.Clean(abs)
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := lockFile(f); err != nil {
		_ = f.Close()
		if errors.Is(err, ErrLocked) {
			return nil, fmt.Errorf("%w: %s", ErrLocked, abs)
		}
		return nil, fmt.Errorf("lock %s: %w", abs, err)
	}
	_ = f.Truncate(0)
	_, _ = f.Seek(0, 0)
	_, _ = fmt.Fprintf(f, "pid=%d\nstarted=%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
	_ = f.Sync()
	return &FileLock{f: f, path: abs}, nil
}

// Path returns the absolute lock file path.
func (l *FileLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Release unlocks and closes the lock file. It is safe to call more than once.
func (l *FileLock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	unlockErr := unlockFile(f)
	closeErr := f.Close()
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}

// StateLockPath returns the lock for the private state root containing dbPath.
func StateLockPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "s2o.lock")
}

// CloneLockPath returns the lock inside a dedicated vault clone's git dir.
// If vaultRepo is not a git working tree, no clone lock path is returned.
func CloneLockPath(vaultRepo string) (string, bool) {
	vaultRepo = strings.TrimSpace(vaultRepo)
	if vaultRepo == "" {
		return "", false
	}
	gitPath := filepath.Join(vaultRepo, ".git")
	info, err := os.Stat(gitPath)
	if err != nil {
		return "", false
	}
	gitDir := gitPath
	if !info.IsDir() {
		b, err := os.ReadFile(gitPath)
		if err != nil {
			return "", false
		}
		line := strings.TrimSpace(string(b))
		if !strings.HasPrefix(strings.ToLower(line), "gitdir:") {
			return "", false
		}
		p := strings.TrimSpace(line[len("gitdir:"):])
		if p == "" {
			return "", false
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(vaultRepo, p)
		}
		gitDir = filepath.Clean(p)
		if st, err := os.Stat(gitDir); err != nil || !st.IsDir() {
			return "", false
		}
	}
	return filepath.Join(gitDir, "s2o.lock"), true
}

// Locks is an ordered set of task locks. Release must be called in reverse
// acquisition order (handled automatically).
type Locks struct {
	locks []*FileLock
}

// LockPaths returns the ordered lock paths used for a task: the state root
// first, then the dedicated clone when it exists.
func LockPaths(stateDir, vaultRepo string) []string {
	paths := []string{filepath.Join(filepath.Clean(stateDir), "s2o.lock")}
	if p, ok := CloneLockPath(vaultRepo); ok && p != paths[0] {
		paths = append(paths, p)
	}
	return paths
}

// AcquireTaskLocks acquires the state-root and dedicated-clone locks in a
// fixed order without waiting. If any lock is busy, previously acquired locks
// are released and ErrLocked is returned.
func AcquireTaskLocks(stateDir, vaultRepo string) (*Locks, error) {
	paths := LockPaths(stateDir, vaultRepo)
	// Sorting makes acquisition order deterministic across processes even if
	// callers pass different directories, while keeping state and clone locks
	// in one canonical order.
	sort.Strings(paths)
	out := &Locks{}
	for _, p := range paths {
		l, err := AcquireFileLock(p)
		if err != nil {
			_ = out.Release()
			return nil, err
		}
		out.locks = append(out.locks, l)
	}
	return out, nil
}

// Paths returns the acquired lock paths.
func (l *Locks) Paths() []string {
	if l == nil {
		return nil
	}
	out := make([]string, 0, len(l.locks))
	for _, x := range l.locks {
		out = append(out, x.Path())
	}
	return out
}

// Release releases all held locks.
func (l *Locks) Release() error {
	if l == nil {
		return nil
	}
	var firstErr error
	for i := len(l.locks) - 1; i >= 0; i-- {
		if err := l.locks[i].Release(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	l.locks = nil
	return firstErr
}
