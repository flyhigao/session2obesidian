package app

import (
	"fmt"
	"path/filepath"

	"github.com/flyhigao/session2obesidian/internal/platform"
)

// acquireTaskLocks takes the process-exclusive locks for the state root and,
// when present, the dedicated vault clone. Callers must release the result.
func (a *App) acquireTaskLocks() (*platform.Locks, error) {
	stateDir := filepath.Dir(a.stateDBPath())
	locks, err := platform.AcquireTaskLocks(stateDir, a.Cfg.VaultRepo)
	if err != nil {
		return nil, fmt.Errorf("acquire task lock: %w", err)
	}
	return locks, nil
}
