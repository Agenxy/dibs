// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procinfo"
)

func (s *Server) prepareClaudeRelay(ctx context.Context, params json.RawMessage, op *core.Op, optIn *bool) error {
	if optIn == nil {
		return nil
	}
	if op.Agent == nil {
		op.Agent = &core.AgentInfo{}
	}
	if !*optIn {
		op.Agent.ClaudeRelay = core.ClaudeRelayDisabled
		return nil
	}
	joinedUpdate := op.Kind == core.OpUpdate && s.eng.VerifyJoinedClaudeRelay(ctx, op.Token)
	if !joinedUpdate && !s.localClaudeRelayBridge(ctx, params, op) {
		return &core.Error{
			Code: "E_BAD_ARG", Msg: "Claude relay requires a verified interactive Claude Desktop session",
			Hint: "call register or update with claude_relay:true from the Claude Desktop session " +
				"that has the app session-message tool",
		}
	}
	op.Agent.Surface, op.Agent.ClaudeRelay = harnessenv.ClaudeDesktop, core.ClaudeRelayEnabled
	return nil
}

func (s *Server) localClaudeRelayBridge(ctx context.Context, params json.RawMessage, op *core.Op) bool {
	peer, connected := localtransport.PeerPID(ctx), localtransport.PeerStart(ctx)
	if peer <= 1 || connected.IsZero() || metaHostless(params) ||
		!slices.Contains(s.eng.SelfHostIDs(), resolveHostID(ctx, params)) {
		return false
	}
	if _, invited := engine.InvitationFrom(ctx); invited {
		return false
	}
	// One decision budget, not a fresh second for each sibling inventory.
	// Unavailable evidence must deny relay authority, never outlive a reply.
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if runtime, _, err := harnessenv.HeadlessPeer(ctx, peer, connected, ""); err != nil || runtime.PID != 0 {
		return false
	}
	if surface, err := harnessenv.DetectContext(ctx, peer); err != nil || surface != harnessenv.ClaudeDesktop {
		return false
	}
	start, err := procinfo.Start(peer)
	if err != nil || !start.Equal(connected) {
		return false
	}
	if op.Kind == core.OpRegister && op.PID == 0 {
		op.PID, op.ProcStart = peer, start.UnixMilli()
	}
	return true
}

func claudeRelayProperty() map[string]any {
	return map[string]any{
		"type":        "boolean",
		"description": "Relay local Claude Desktop wakes. False opts out.",
	}
}
