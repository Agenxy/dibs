// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"sync/atomic"
	"time"

	"github.com/agenxy/dibs/internal/harnessenv"
)

// Tests replace the process edge, not a flag on the turn or contact decision.
var wakeAppLifetimeProbe = func() *atomic.Value {
	v := new(atomic.Value)
	v.Store(harnessenv.ObserveWakeAppLifetime)
	return v
}()

func (e *Engine) observeWakeAppLifetime() {
	app := wakeAppLifetimeProbe.Load().(func() harnessenv.WakeAppLifetime)()
	e.wakeAppLifetime.Store(&app)
}

func (e *Engine) currentWakeAppLifetime() harnessenv.WakeAppLifetime {
	if app := e.wakeAppLifetime.Load(); app != nil {
		return *app
	}
	return harnessenv.WakeAppLifetime{}
}

func (e *Engine) recentWakeTurn(turn harnessenv.WakeTurn, now time.Time) bool {
	// A ticker dates admission, not this decision. A concurrently completed
	// process sample may legitimately be newer than the tick that queued it.
	now = laterContactTime(now, time.Now())
	return turn.ActiveSince(now, now.Add(-contactActivityGrace), e.currentWakeAppLifetime())
}
