// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type requestStageKey struct{}

// RequestStageTrace is an opt-in diagnostic for one request. It retains only
// the latest stage and elapsed time. No headers, arguments or results enter it.
type RequestStageTrace struct {
	mu      sync.Mutex
	stage   string
	started time.Time
}

// WithRequestStageTrace opts a request into stage tracking.
func WithRequestStageTrace(ctx context.Context, trace *RequestStageTrace) context.Context {
	return context.WithValue(ctx, requestStageKey{}, trace)
}

func requestStageTraceFrom(ctx context.Context) *RequestStageTrace {
	trace, _ := ctx.Value(requestStageKey{}).(*RequestStageTrace)
	return trace
}

// MarkRequestStage records a static stage label when the caller has opted in.
func MarkRequestStage(ctx context.Context, stage string) {
	if trace := requestStageTraceFrom(ctx); trace != nil && ctx.Err() == nil {
		trace.mark(stage)
	}
}

// Reset starts a fresh record before the request is written to the transport.
func (t *RequestStageTrace) Reset() {
	t.mark("transport")
}

func (t *RequestStageTrace) mark(stage string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stage, t.started = stage, time.Now()
}

func (t *RequestStageTrace) current() (string, time.Time) {
	if t == nil {
		return "", time.Time{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stage, t.started
}

func (t *RequestStageTrace) String() string {
	stage, started := t.current()
	return fmt.Sprintf("stage=%s elapsed=%s", stage, time.Since(started).Round(time.Millisecond))
}
