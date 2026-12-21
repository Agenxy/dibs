// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/bridgeoutage"
	"github.com/agenxy/dibs/internal/mcp"
)

const outageStreamSilence = 90 * time.Second

type outageStreamWatch struct {
	mu       sync.Mutex
	monitor  *bridgeOutage
	cancel   context.CancelFunc
	timer    outageTimer
	last     bridgeoutage.Sample
	acked    bool
	promised bool
	done     bool
}

func (m *bridgeOutage) watch(cancel context.CancelFunc) *outageStreamWatch {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	disabled := m.disabled || m.ctx.Err() != nil
	m.mu.Unlock()
	if disabled {
		return nil
	}
	w := &outageStreamWatch{monitor: m, cancel: cancel}
	w.mu.Lock()
	w.last, _ = m.inputs.clocks()
	w.arm(outageStreamSilence) // bound the existing request until a valid ACK
	w.mu.Unlock()
	return w
}

func (w *outageStreamWatch) arm(after time.Duration) {
	if w.timer != nil {
		w.timer.Stop()
	}
	w.timer = w.monitor.inputs.after(after, w.expire)
}

func (w *outageStreamWatch) stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.done = true
	if w.timer != nil {
		w.timer.Stop()
	}
}

func (w *outageStreamWatch) acknowledged(promised bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return
	}
	w.acked, w.promised = true, promised
	w.last, _ = w.monitor.inputs.clocks()
	if promised {
		w.arm(outageStreamSilence)
	} else if w.timer != nil {
		w.timer.Stop() // an older quiet hub made no keepalive promise
	}
	w.mu.Unlock()
	w.monitor.observe(bridgeoutage.Activity)
}

func (w *outageStreamWatch) activity(keepalive bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.done || !w.acked {
		w.mu.Unlock()
		return
	}
	if keepalive {
		w.promised = true // measured activity, not a release-number guess
	}
	w.last, _ = w.monitor.inputs.clocks()
	if w.promised {
		w.arm(outageStreamSilence)
	}
	w.mu.Unlock()
	w.monitor.observe(bridgeoutage.Activity)
}

func (w *outageStreamWatch) expire() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done || w.acked && !w.promised {
		return
	}
	if w.monitor.ctx.Err() != nil {
		w.done = true
		w.cancel()
		return
	}
	now, err := w.monitor.inputs.clocks()
	network := w.monitor.inputs.network()
	awake := now.Awake - w.last.Awake
	if err != nil || !network || !now.ContinuousSince(w.last) {
		w.last = now
		w.monitor.observe(bridgeoutage.Check) // sleep/offline cannot spend grace
		w.arm(outageStreamSilence)
		return
	}
	if awake < outageStreamSilence {
		w.arm(outageStreamSilence - awake)
		return
	}
	w.done = true
	w.cancel() // only this stalled request, into the existing reconnect loop
}

func wakeAcknowledgement(data []byte, host string) (valid, keepalive bool) {
	var frame struct {
		Method string `json:"method"`
		Params struct {
			Notifications struct {
				Resources []string `json:"resourceSubscriptions"`
			} `json:"notifications"`
			Meta map[string]json.RawMessage `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &frame) != nil || frame.Method != "notifications/subscriptions/acknowledged" {
		return false, false
	}
	var statedHost string
	if json.Unmarshal(frame.Params.Meta[mcp.HostMetaKey], &statedHost) != nil || statedHost != host {
		return false, false
	}
	found := false
	for _, uri := range frame.Params.Notifications.Resources {
		found = found || uri == mcp.WakeURI
	}
	if !found {
		return false, false
	}
	var milliseconds int64
	_ = json.Unmarshal(frame.Params.Meta[mcp.WakeKeepaliveMetaKey], &milliseconds)
	return true, milliseconds == 25000
}
