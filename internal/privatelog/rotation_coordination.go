// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package privatelog

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

func (r *rotation) checkCurrent() error {
	if r.owner == nil {
		owned, err := r.acquireOwnership()
		if err != nil || !owned {
			return err
		}
		// A late holder may still have the previous holder's archived inode.
		// Reopen/rebind BEFORE measuring or rotating on the new ownership.
		if err := r.adoptCurrent(); err != nil {
			r.releaseOwnership()
			return err
		}
	}
	info, err := r.file.Stat()
	if err != nil || info.Size() <= r.limit {
		return err
	}
	if err := r.rotate(); err != nil {
		return err
	}
	r.warned = false
	return nil
}

func (r *rotation) acquireOwnership() (bool, error) {
	// Exactly one process rotates for its lifetime. Refused second startups
	// only append; if an old owner exits, a nonholder retries on its next line.
	// Never wait in a serving log handler.
	lock, err := localtransport.OpenPrivateLock(filepath.Join(filepath.Dir(r.path), RotationLockName))
	if err != nil {
		return false, err
	}
	if err := paths.LockExclusive(lock, false); err != nil {
		_ = lock.Close()
		if paths.LockHeldElsewhere(err) {
			return false, nil
		}
		return false, err
	}
	r.owner = lock
	return true, nil
}

func (r *rotation) releaseOwnership() {
	if r.owner != nil {
		_ = paths.UnlockAndClose(r.owner)
		r.owner = nil
	}
}

func (r *rotation) adoptCurrent() error {
	if err := localtransport.CheckDir(filepath.Dir(r.path), false); err != nil {
		return err
	}
	if err := localtransport.PrivateLog(r.path); err != nil {
		return err
	}
	opened, err := r.file.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(r.path)
	if err != nil || os.SameFile(opened, current) {
		return err
	}
	// A refused second startup can have rotated the shared log. Continue on
	// its verified canonical sink rather than filling an old/unlinked archive.
	next, err := localtransport.OpenPrivateLog(r.path)
	if err != nil {
		return err
	}
	stable, err := duplicate(next)
	_ = next.Close()
	if err != nil {
		return err
	}
	if err := bind(stable); err != nil {
		restore := bind(r.file)
		_ = stable.Close()
		return errors.Join(err, restore)
	}
	_ = r.file.Close()
	r.file = stable
	r.warned = false
	return nil
}
