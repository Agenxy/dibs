// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/localtransport"
)

// Registration, resume and rebind share the same verified local ancestry.
// The CLI uses the same MCP register call without bridge metadata.
func (s *Server) prepareHostedIdentity(ctx context.Context, params json.RawMessage, op *core.Op) {
	peer := localtransport.PeerPID(ctx)
	hostID := resolveHostID(ctx, params)
	_, invited := engine.InvitationFrom(ctx)
	if peer <= 1 || invited || metaHostless(params) || !slices.Contains(s.eng.SelfHostIDs(), hostID) {
		return
	}
	claimed, stamp, supplied := suppliedBridgeProcess(params)
	if supplied && (claimed != peer || stamp == "") {
		return
	}
	runtime, ancestors := harnessenv.HeadlessPeer(ctx, peer, localtransport.PeerStart(ctx), stamp)
	if runtime.PID == 0 {
		return
	}
	host, created := s.eng.FindHeadlessHost(ctx, op.Name, op.Nonce, op.Token, ancestors)
	if host == "" {
		// An observed headless launch cannot inherit the outer app surface,
		// even if the parent chain does not identify a unique hosting agent.
		if op.Kind == core.OpRegister && op.Agent != nil {
			op.Agent.Surface = "cli"
		}
		return
	}
	if op.Agent == nil {
		op.Agent = &core.AgentInfo{}
	}
	op.Agent.HostID, op.Agent.Surface = hostID, harnessenv.Headless
	op.Agent.HostedBy, op.Agent.HostedByCreated = host, created
	if op.Kind == core.OpRegister || op.Kind == core.OpResume {
		op.PID, op.ProcStart = runtime.PID, runtime.Start
	}
}
