// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// ObserveBridge owns one admitted reconnect completion, including its existing
// one-second inventory and single one-second retry. Admission and worker
// accounting happen on the writer; observation itself never holds that writer.
// The daemon's root context contains no request credentials or expired request
// inventory budget. Shutdown cancels and joins this worker before Done closes.
func (e *Engine) ObserveBridge(ctx context.Context, observe func(context.Context)) (<-chan struct{}, error) {
	done := make(chan struct{})
	// Once handed to the writer, admission needs a definitive acknowledgement:
	// a caller disconnect must not release a reservation whose worker started.
	// send still refuses admission when the daemon's stopping channel closes.
	_, err := e.query(context.WithoutCancel(ctx), func() core.Result {
		finish := e.startWakeWorker("", "bridge-reconnect")
		worker, cancel := context.WithTimeout(e.deliveryContext(), 2*time.Second)
		go func() {
			defer finish()
			defer close(done)
			defer cancel()
			observe(worker)
		}()
		return nil
	})
	return done, err
}

// Completion guards read only bounded, derived reservation generations. Check
// them ON the writer as well as before off-loop I/O, not merely before enqueue.
func bridgeObservationCurrent(guards []func() bool) bool {
	for _, current := range guards {
		if current != nil && !current() {
			return false
		}
	}
	return true
}
