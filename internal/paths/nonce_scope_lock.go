// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package paths

import (
	"fmt"
	"os"
	"time"
)

// LockNonceScope excludes the current bridge writers while a stopped board's
// private cache files are copied. The cache writer also uses the legacy lock.
func LockNonceScope(path string) (func(), error) {
	f, err := os.OpenFile(path+".scope.lock", os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- fixed private cache path.
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Second)
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		if err := LockExclusive(f, false); err == nil {
			return func() { _ = UnlockAndClose(f) }, nil
		} else if !LockHeldElsewhere(err) || time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("credential cache is busy or unavailable: %w", err)
		}
		<-retry.C
	}
}
