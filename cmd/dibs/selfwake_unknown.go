// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"log/slog"
	"time"
)

// Existing batch callbacks back off, rather than polling a rewritten sidecar
// five times a second. New arrivals can trigger an early check, so the elapsed
// floor also prevents a mail burst from exhausting this grace in seconds.
const selfWakeUnknownLimit = 10

// Overridden only inside the isolated stdio test subprocess. Production never
// reads a flag or environment variable that can shorten this policy.
var (
	selfWakeUnknownGrace    = time.Minute
	selfWakeUnknownRetryCap = 30 * time.Second
)

func (w *selfWaker) unknownExhausted(err error, version uint64) bool {
	w.mu.Lock()
	if w.version != version {
		w.mu.Unlock()
		return false
	}
	identityUnknown := errors.Is(err, errWakeIdentityUnknown)
	if !identityUnknown && !errors.Is(err, errWakeDaemonUnavailable) {
		w.unknown, w.uncertain, w.unknownSince = 0, 0, time.Time{}
		w.mu.Unlock()
		return false
	}
	if w.uncertain < selfWakeUnknownLimit {
		w.uncertain++
	}
	// An unreachable server says nothing about the native caller and cannot
	// take over its route. Keep the arrival without spending identity evidence.
	if !identityUnknown {
		w.mu.Unlock()
		return false
	}
	if w.unknownSince.IsZero() {
		w.unknownSince = time.Now()
	}
	if w.unknown < selfWakeUnknownLimit {
		w.unknown++
	}
	exhausted := w.unknown == selfWakeUnknownLimit && time.Since(w.unknownSince) >= selfWakeUnknownGrace
	w.mu.Unlock()
	if exhausted && w.surrenderFor(true) {
		slog.Warn("native identity stayed unknown; giving the session socket back",
			"identity_evaluation_limit", selfWakeUnknownLimit,
			"hint", "inspect the native sidecar, board authority and saved custody; "+
				"the bridge will not reclaim this route without a completed verified native call")
	}
	return exhausted
}

func (w *selfWaker) rebuildDelay() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rebuildDelayLocked()
}

func (w *selfWaker) rebuildDelayLocked() time.Duration {
	delay := selfWakeBatchWindow << w.uncertain
	return min(delay, selfWakeUnknownRetryCap)
}

func (w *selfWaker) unknownSuspended(session string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.surrendered && w.unknownSurrender && w.session == session
}

// Only the completed verified native-reply observer calls this, never the
// reconnect or batch loops. A failed socket write still cannot reclaim itself.
func (w *selfWaker) resumeUnknown(session string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.surrendered || !w.unknownSurrender || !w.surrenderDone || w.session != session {
		return false
	}
	w.version++
	w.surrendered, w.unknownSurrender, w.surrenderDone = false, false, false
	w.unknown, w.timer = 0, nil
	w.uncertain, w.unknownSince = 0, time.Time{}
	return true
}

// Caller holds iw.mu after a completed verified native call. Old no-write
// attempts are not spent presentation; the fresh stream may replay their gap.
func (iw *inboxWatcher) resumeUnknownLocked(session string) {
	if !iw.waker.resumeUnknown(session) {
		return
	}
	for _, st := range iw.streams {
		if st.session == session {
			st.attempted = st.since
		}
	}
}

// Caller holds iw.mu. Surrendered stream records retain qualification/cursors
// for the next verified call, not live delivery authority or cohort membership.
func (iw *inboxWatcher) wakeSourcesLocked() []wakeDigestSource {
	var sources []wakeDigestSource
	for _, st := range iw.streams {
		if !st.released {
			sources = append(sources, st.source)
		}
	}
	return sources
}
