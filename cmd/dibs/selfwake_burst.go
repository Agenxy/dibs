// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"log/slog"
	"strings"
	"time"
)

const selfWakeBatchWindow = 200 * time.Millisecond

type bridgeWakeArrival struct {
	stream *inboxStream
	meta   map[string]any
	line   string
}

// The fixed window starts at the first new event, never resets on replay,
// and the one shared writer refreshes the whole owned batch when it closes.
func (iw *inboxWatcher) queueWake(st *inboxStream, meta map[string]any, line string, waker *selfWaker) {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	if st.released {
		return
	}
	iw.arrivals = append(iw.arrivals, bridgeWakeArrival{st, meta, line})
	if iw.sending {
		iw.early = true
		return
	}
	if iw.burst != nil {
		if iw.burstRetry && iw.burst.Stop() {
			iw.burstRetry = false
			iw.burst = time.AfterFunc(selfWakeBatchWindow, func() { iw.flushWakeBatch(waker) })
		}
		return
	}
	iw.burst = time.AfterFunc(selfWakeBatchWindow, func() { iw.flushWakeBatch(waker) })
}

func (iw *inboxWatcher) flushWakeBatch(waker *selfWaker) {
	iw.mu.Lock()
	batch := iw.arrivals
	iw.arrivals, iw.burst, iw.sending = nil, nil, true
	iw.burstRetry, iw.early = false, false
	iw.mu.Unlock()
	defer func() {
		iw.mu.Lock()
		defer iw.mu.Unlock()
		iw.sending = false
		if len(iw.arrivals) > 0 && waker.canReach() {
			delay := waker.rebuildDelay()
			if iw.early {
				delay = selfWakeBatchWindow
			}
			iw.burstRetry = delay > selfWakeBatchWindow
			iw.burst = time.AfterFunc(delay, func() { iw.flushWakeBatch(waker) })
		}
	}()
	if len(batch) == 0 || !waker.canReach() {
		return
	}
	// Current servers refresh the authenticated owned cohort inside wake.
	// Legacy digest-only servers cannot: retain each distinct supplied digest
	// instead of advancing both cursors after writing only the last mailbox.
	seen := map[string]bool{}
	var lines []string
	for _, arrival := range batch {
		if !seen[arrival.line] {
			seen[arrival.line] = true
			lines = append(lines, arrival.line)
		}
	}
	if err := waker.wake(strings.Join(lines, "\n")); err != nil {
		if wakeNeedsRebuild(err) && waker.canReach() {
			iw.requeueWakeBatch(batch)
		}
		slog.Debug("could not put a batched notice into this session; keeping its cursor", "err", err)
		return
	}
	for _, arrival := range batch {
		iw.noteSerial(arrival.stream, arrival.meta)
	}
}

// A refresh invalidated before writing spends neither its surviving events
// nor a socket-failure retry. Rebuild through the same batch scheduler, never
// restoring a released or replaced stream from the captured batch.
func (iw *inboxWatcher) requeueWakeBatch(batch []bridgeWakeArrival) {
	iw.mu.Lock()
	defer iw.mu.Unlock()
	for _, arrival := range batch {
		st := arrival.stream
		if !st.released && iw.streams[st.key] == st {
			iw.arrivals = append(iw.arrivals, arrival)
		}
	}
}
