// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "context"

type wakeStageKey struct{}

type wakeStageObservation struct {
	agent string
	trace *RequestStageTrace
}

// WithWakeStageTrace opts an engine lifetime into fixed-label wake diagnostics
// for one recipient. It is distinct from request tracing: Board polling and
// sender wakes must not overwrite an asynchronous recipient's stalled stage.
// No participant data, arguments, results or replayable state enter the trace.
func WithWakeStageTrace(ctx context.Context, agent string, trace *RequestStageTrace) context.Context {
	trace.mark("wake pending")
	return context.WithValue(ctx, wakeStageKey{}, wakeStageObservation{agent, trace})
}

func (e *Engine) markWakeStage(agent, stage string) {
	observation, ok := e.deliveryContext().Value(wakeStageKey{}).(wakeStageObservation)
	if ok && observation.agent == agent {
		observation.trace.mark(stage)
	}
}
