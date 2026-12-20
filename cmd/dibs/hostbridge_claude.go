// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// A read-only observation executes on the host with the Desktop records.
// It never writes a peer socket, queues input, or opens the application.
func observeHostClaude(thread string) engine.ClaudeHostObservation {
	if !core.LooksLikeThreadID(thread) {
		return engine.ClaudeHostObservation{}
	}
	app, current := harnessenv.ClaudeAppSessionNow("", thread)
	if sidecar := harnessenv.ClaudeHostSession(thread); sidecar != "" && sidecar != app {
		app, current = sidecar, ""
	}
	if !harnessenv.IsClaudeAppSession(app) {
		return engine.ClaudeHostObservation{}
	}
	desktop := harnessenv.ObserveClaudeDesktop(app, "")
	if desktop.Process.PID > 1 && slices.Contains(desktop.KnownCLIs, thread) {
		observation := engine.ClaudeHostObservation{App: app, Process: desktop.Process}
		if desktop.Process.Session != thread {
			lineage := slices.DeleteFunc(desktop.KnownCLIs, func(id string) bool { return !core.LooksLikeThreadID(id) })
			slices.Sort(lineage)
			lineage = slices.Compact(lineage)
			if len(lineage) <= engine.MaxClaudeHostLineage {
				observation.Lineage = lineage
			}
		}
		return observation
	}
	present := harnessenv.ClaudeDesktopProcessPresent(app, thread, current)
	cold := !present && (current == "" || !harnessenv.ClaudeSessionRunning(current))
	return engine.ClaudeHostObservation{App: app, Cold: cold}
}

func (b *wakeBridge) attestClaude(ctx context.Context, wr engine.WakeRequest) {
	if !b.claudeObservation || wr.Host != b.host || !wr.NoNavigation {
		return
	}
	obs := b.observeClaude(wr.Thread)
	reportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_ = b.report(reportCtx, engine.WakeResult{
		ID: wr.ID, Host: b.host, ClaudeObservation: wr.ClaudeObservation, ClaudeHost: &obs,
	})
}
