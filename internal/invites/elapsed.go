// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package invites

import (
	"errors"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/clocktrust"
)

type elapsedLeases struct {
	mu     sync.Mutex
	uptime func() (time.Duration, bool)
	byName map[string]elapsedLease
}

type elapsedLease struct {
	digest   string
	started  time.Duration
	deadline time.Duration
}

// NewDaemonStore shares elapsed leases among HTTP, writer admission and
// transfers. A CLI or replacement process never inherits these leases.
func NewDaemonStore(dir string, clock func() (time.Time, bool)) Store {
	return Store{Dir: dir, Clock: clock, leases: &elapsedLeases{
		uptime: clocktrust.Uptime, byName: make(map[string]elapsedLease),
	}}
}

func (l *elapsedLeases) put(e Entry, ttl time.Duration) error {
	if l == nil {
		return errors.New("invitation expiry is unconfirmed; synchronize the board's clock and retry")
	}
	up, ok := l.uptime()
	if !ok {
		return errors.New("invitation elapsed time is unavailable; synchronize the board's clock and retry")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for name, lease := range l.byName {
		if up >= lease.deadline {
			delete(l.byName, name)
		}
	}
	if _, exists := l.byName[e.Name]; !exists && len(l.byName) >= 1024 {
		return policyError("this process is at its 1024 elapsed invitation limit; retry after synchronization")
	}
	l.byName[e.Name] = elapsedLease{digest: e.Digest, started: up, deadline: up + ttl}
	return nil
}

func (l *elapsedLeases) alive(e Entry) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	lease, exists := l.byName[e.Name]
	if !exists || lease.digest != e.Digest {
		return false
	}
	up, ok := l.uptime()
	return ok && up >= lease.started && up < lease.deadline
}

// AdmissionRecheck is called immediately before an elapsed invite uses the
// writer. A concurrent store change makes this call fail closed. The writer
// does not wait for CLI writers to release the store lock.
func (s Store) AdmissionRecheck(entry Entry) func() error {
	if !entry.ProcessOnly {
		return nil
	}
	return func() error {
		return s.withLock(false, false, func(entries map[string]Entry) error {
			current, ok := entries[entry.Name]
			if !ok || !current.ProcessOnly || current.Digest != entry.Digest || !s.leases.alive(current) {
				return errors.New("this process-only invitation expired or was replaced")
			}
			return nil
		})
	}
}
