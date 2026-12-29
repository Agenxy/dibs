// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

// markShownAtStop records mail that a blocking Stop put into the agent's
// context.
//
// SEEN IS THE END OF IT. Dibs is a messenger, like email: it delivers, and
// what happens next is the agent's decision. A question used to come back
// every two minutes for as long as it was open. Every return bought a model
// turn, and one agent was handed the same six questions 92 times.
//
// A socket write proves nothing about the reader, so it does not count here:
// mail that may never have been seen keeps its retry.
func (e *Engine) markShownAtStop(event string, keys []string) {
	if !isStopEvent(event) {
		return
	}
	for _, key := range keys {
		e.stopShown[key] = true
	}
}
