package main

import (
	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/tx"
)

// acquireWriteLock takes the package-manager write lock for cfg's root. All
// mutating commands share this lock; read-only query commands never acquire it.
func acquireWriteLock(cfg *config.Config) (func(), error) {
	lock, err := tx.AcquireLock(cfg.LockPath())
	if err != nil {
		return nil, err
	}
	return lock.Release, nil
}
