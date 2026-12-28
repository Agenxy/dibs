// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package paths

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrNonceScopeBusy reports a lock another process held for the whole wait.
// The caller changed nothing, so it may repeat the same operation.
var ErrNonceScopeBusy = errors.New("credential cache is busy")

const (
	nonceScopeWait = 2 * time.Second
	// One writer rewrites and syncs the whole cache. After a restart every
	// session does so once, so a bridge waits for several of them.
	nonceScopeWriterWait = 15 * time.Second
)

// LockNonceScopeForWrite is LockNonceScope with the time a queue of bridge
// writers needs.
func LockNonceScopeForWrite(path string) (func(), error) {
	return lockNonceScope(path, nonceScopeWriterWait)
}

// LockNonceScope excludes the current bridge writers while a stopped board's
// private cache files are copied. The cache writer also uses the legacy lock.
func LockNonceScope(path string) (func(), error) {
	return lockNonceScope(path, nonceScopeWait)
}

func lockNonceScope(path string, wait time.Duration) (func(), error) {
	f, err := os.OpenFile(path+".scope.lock", os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- fixed private cache path.
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		if err := LockExclusive(f, false); err == nil {
			return func() { _ = UnlockAndClose(f) }, nil
		} else if !LockHeldElsewhere(err) {
			_ = f.Close()
			return nil, fmt.Errorf("credential cache is unavailable: %w", err)
		} else if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("%w: %w", ErrNonceScopeBusy, err)
		}
		<-retry.C
	}
}
