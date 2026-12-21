// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/hex"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) currentHostBridge(host string, bridge *hostBridge) bool {
	e.hostWakes.mu.Lock()
	defer e.hostWakes.mu.Unlock()
	return e.hostWakes.bridges[host] == bridge
}

// The live app can change while the host stream stays connected. Reuse the
// existing maintenance tick and the joined bridge's bounded read-only lane.
func (e *Engine) scanJoinedCodexEpochs() {
	e.hostWakes.mu.Lock()
	bridges := make(map[string]*hostBridge)
	for host, bridge := range e.hostWakes.bridges {
		if bridge.codexEpoch {
			bridges[host] = bridge
		}
	}
	e.hostWakes.mu.Unlock()
	for host, bridge := range bridges {
		e.startJoinedCodexEpochCheck(host, bridge)
	}
}

func (e *Engine) startJoinedCodexEpochCheck(host string, bridge *hostBridge) {
	if !bridge.codexEpoch {
		return
	}
	credential := e.state.HostCredentials[host]
	principal := core.HostPrincipal{HostID: host, Generation: credential.Generation}
	if !e.state.HostPrincipalActive(principal) {
		return
	}
	request := e.enqueueCodexHostCheck("", host, "", bridge, CodexHostCheck{AppEpoch: true})
	if request == nil {
		return
	}
	ctx := e.deliveryContext()
	finish := e.startWakeWorker("", "joined-codex-app-observation")
	go func() {
		defer finish()
		report := e.waitCodexHostCheck(ctx, request)
		if report == nil || !validJoinedCodexEpoch(report.AppEpoch) {
			return
		}
		_, _ = e.query(ctx, func() core.Result {
			if e.state.HostPrincipalActive(principal) && e.currentHostBridge(host, bridge) {
				e.observeJoinedCodexEpoch(host, report.AppEpoch, time.Now())
			}
			return nil
		})
	}()
}

func validJoinedCodexEpoch(epoch string) bool {
	if len(epoch) != 64 {
		return false // empty, unknown and absent cannot invalidate a receipt
	}
	_, err := hex.DecodeString(epoch)
	return err == nil
}

// An accepted native wake can supply the first app identity before the
// next periodic probe, for example if the app was absent when we attached.
func (e *Engine) rememberJoinedCodexBaseline(host, epoch string) {
	memory := &e.restartWakes
	if epoch == "" || memory.joinedCodexEpoch[host] != "" {
		return
	}
	if memory.joinedCodexEpoch == nil {
		memory.joinedCodexEpoch = map[string]string{}
	}
	// recordCommandWritten persists this baseline with the wake receipt.
	memory.joinedCodexEpoch[host] = epoch
}

// Scope the process identity to the enrolled computer. An initial reading
// gives no evidence of a restart. A replacement process invalidates the
// previous app's receipts without consuming the underlying mail.
func (e *Engine) observeJoinedCodexEpoch(host, epoch string, now time.Time) {
	memory := &e.restartWakes
	previous := memory.joinedCodexEpoch[host]
	if previous == epoch {
		return
	}
	if memory.joinedCodexEpoch == nil {
		memory.joinedCodexEpoch = map[string]string{}
	}
	if previous != "" {
		for _, l := range e.state.Agents {
			if !codexStartupCandidate(l) || e.remoteHostOf(l) != host {
				continue
			}
			e.resetCommandIncarnationKeeping(l.ID, "joined:"+host+":"+epoch, epoch)
			e.rearmBlockingWake(l, now)
		}
	}
	// Save the new epoch only after all invalidations. A partial earlier
	// snapshot still advertises the old epoch and will be reconciled again.
	memory.joinedCodexEpoch[host] = epoch
	e.saveRestartWakes()
}
