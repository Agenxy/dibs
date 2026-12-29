// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"log/slog"
)

// Count evaluations, not elapsed time or arrivals. Repeated mail cannot reset
// this budget; only a clear result does. The existing batch/retry timer drives it.
const selfWakeUnknownLimit = 8

func (w *selfWaker) unknownExhausted(err error, version uint64) bool {
	w.mu.Lock()
	if w.version != version {
		w.mu.Unlock()
		return false
	}
	if !errors.Is(err, errWakeIdentityUnknown) {
		w.unknown = 0
		w.mu.Unlock()
		return false
	}
	if w.unknown < selfWakeUnknownLimit {
		w.unknown++
	}
	exhausted := w.unknown == selfWakeUnknownLimit
	w.mu.Unlock()
	if exhausted && w.surrenderFor(true) {
		slog.Warn("native identity stayed unknown; giving the session socket back",
			"evaluations", selfWakeUnknownLimit,
			"hint", "inspect the native sidecar, board authority and saved custody; "+
				"the bridge will not reclaim this route without a completed verified native call")
	}
	return exhausted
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
