// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// FindHeadlessHost matches the already observed native parent chain against
// local registrations. PID reuse and shared runtime PIDs cannot pick an agent.
func (e *Engine) FindHeadlessHost(
	ctx context.Context, name, nonce, token string, ancestors []harnessenv.SessionProcess,
) (string, uint64) {
	res, err := e.query(ctx, func() core.Result {
		caller := e.state.AgentByToken(token)
		for _, p := range ancestors {
			host, ambiguous := e.hostingAgentAt(p, name, nonce, caller)
			if ambiguous {
				return nil // this process alone cannot identify a thread
			}
			if host != nil {
				return core.Result{"id": host.ID, "created": host.CreatedSerial}
			}
		}
		return nil
	})
	if err != nil {
		return "", 0
	}
	id, _ := res["id"].(string)
	created, _ := res["created"].(uint64)
	return id, created
}

func (e *Engine) hostingAgentAt(
	p harnessenv.SessionProcess, name, nonce string, caller *core.Agent,
) (*core.Agent, bool) {
	var host *core.Agent
	for _, a := range e.state.Agents {
		if a.Retired() || a == caller || a.Name == name || (nonce != "" && a.Nonce == nonce) || a.PID != p.PID ||
			a.ProcStart != p.Start || a.Agent == nil || a.Agent.HostID == "" || !e.ownsHost(a) || invitedAgent(a) {
			continue
		}
		if host != nil {
			return nil, true
		}
		host = a
	}
	return host, false
}

func hostedHeadlessly(a *core.Agent) bool {
	// The host ID and incarnation come from native ancestry. A surface label
	// can describe the outer desktop app even when it hosts a headless fork.
	return a != nil && a.Agent != nil && a.Agent.HostedBy != "" && a.Agent.HostedByCreated != 0
}

// A nested bridge can inherit the outer app's label even without enough
// native evidence to identify the process that hosts it.
func compatibleHarnessSurface(harness, surface string) string {
	if surface == harnessenv.ClaudeDesktop {
		switch harness {
		case "codex", "codex-cli", "codex-mcp-client", "openai codex", antigravity.Harness, antigravity.Client, "agy":
			return "unknown"
		}
	}
	return surface
}

func prepareSurfaceUpdate(op *core.Op, actor *core.Agent) bool {
	if op.Agent == nil || (op.Kind != core.OpUpdate && op.Kind != core.OpBindSession) {
		return false
	}
	if op.Agent.HostedBy != "" && op.Agent.HostedByCreated != 0 {
		return false // this call observed the hosting runtime itself
	}
	if !hostedHeadlessly(actor) {
		op.Agent.Surface = compatibleHarnessSurface(wakeHarness(actor), op.Agent.Surface)
		return false
	}
	// An ambient call can still carry the outer app label. Register observes
	// where a new launch actually lives.
	op.Agent.Surface = ""
	return op.BridgeSurfaceEvidence
}

func (e *Engine) headlessHost(a *core.Agent) *core.Agent {
	if !hostedHeadlessly(a) || !e.ownsHost(a) {
		return nil
	}
	host := e.state.Agents[a.Agent.HostedBy]
	if host.Retired() || host.ID == a.ID || host.CreatedSerial != a.Agent.HostedByCreated || !e.ownsHost(host) {
		return nil
	}
	return host
}

func (e *Engine) headlessMessage(a *core.Agent) string {
	if host := e.headlessHost(a); host != nil {
		return fmt.Sprintf("%s runs headlessly under %s. Dibs cannot wake it. Its mail waits for its next run.",
			a.Name, host.Name)
	}
	return fmt.Sprintf("%s registered headlessly. Dibs cannot wake it. Its mail waits for its next run.", a.Name)
}

func (e *Engine) addHeadlessAdvice(res core.Result, a *core.Agent) {
	if hostedHeadlessly(a) {
		warning := core.Result{"status": "headless", "message": e.headlessMessage(a)}
		if host := e.headlessHost(a); host != nil {
			warning["host_agent"] = host.ID
		}
		res["binding_warning"] = warning
	}
}

func (e *Engine) escalateHeadlessContact(a *core.Agent) {
	e.escalateHostedContact(a, e.headlessHost(a), "")
}

func (e *Engine) escalateHostedContact(a, host *core.Agent, reason core.ContactReason) {
	if a.Retired() || host == nil {
		return
	}
	for _, m := range e.state.Inbox(a.ID) {
		if m.State != core.MsgStatePending || m.ContactEscalatedAt != 0 || !m.ContactEligible() {
			continue
		}
		op := &core.Op{
			Kind: core.OpContactHosted, AgentID: a.ID, To: host.ID, MsgSerial: m.Serial, ContactReason: reason,
		}
		if e.state.Admit(op) == nil {
			if _, err := e.applyAndLedger(op, time.Now()); err != nil {
				slog.Error("could not record hosting contact", "agent", a.ID, "host_agent", host.ID, "err", err)
			}
		}
	}
}
