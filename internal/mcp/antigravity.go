// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/localtransport"
)

type antigravityCallKey struct{}

type antigravityCall struct {
	conversation string
	joined       bool
}

var verifyAntigravityBridge = antigravity.Bridge

func antigravityClaim(params json.RawMessage) (string, bool) {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(params, &p) != nil || string(p.Meta[antigravity.BridgeMeta]) != "true" {
		return "", false
	}
	var conversation string
	_ = json.Unmarshal(p.Meta[antigravity.ConversationMeta], &conversation)
	if !core.LooksLikeThreadID(conversation) {
		conversation = ""
	}
	return conversation, true
}

func (s *Server) antigravityCall(ctx context.Context, params json.RawMessage) *antigravityCall {
	peer := localtransport.PeerPID(ctx)
	if peer <= 1 {
		return nil
	}
	if _, invited := engine.InvitationFrom(ctx); invited {
		return nil
	}
	conversation, marked := antigravityClaim(params)
	if !marked || metaHostless(params) || !slices.Contains(s.eng.SelfHostIDs(), resolveHostID(ctx, params)) {
		return nil
	}
	_, ok := verifyAntigravityBridge(peer)
	if !ok {
		return nil
	}
	return &antigravityCall{conversation: conversation}
}

func (s *Server) prepareSessionForTool(
	ctx context.Context, tool, token string, params json.RawMessage,
) context.Context {
	if _, scoped := engine.HostPrincipalFrom(ctx); scoped {
		switch tool {
		case "register", "resume", "check_in":
			if conversation, _ := antigravityClaim(params); conversation != "" {
				return context.WithValue(ctx, antigravityCallKey{}, &antigravityCall{
					conversation: conversation, joined: true,
				})
			}
		}
		return ctx // local process observation cannot authenticate a joined host
	}
	if app := s.antigravityCall(ctx, params); app != nil {
		return context.WithValue(ctx, antigravityCallKey{}, app)
	}
	if _, invited := engine.InvitationFrom(ctx); invited {
		return ctx
	}
	// Attach before the tool, so check_in can return the current session.
	s.adoptSession(ctx, token, params)
	return s.observeSessionProcess(ctx, params, token)
}

func (s *Server) bindAntigravityCall(ctx context.Context, tool, token string, res core.Result) {
	app, _ := ctx.Value(antigravityCallKey{}).(*antigravityCall)
	if app == nil {
		return
	}
	switch tool {
	case "register", "resume":
		token, _ = res["token"].(string)
	case "check_in":
	default:
		return
	}
	if app.joined {
		s.eng.RequestJoinedAntigravityCheck(ctx, token, app.conversation)
	} else if token != "" {
		s.eng.BindAntigravity(ctx, token, app.conversation)
	}
}

func (s *Server) prepareAgentRegistration(
	ctx context.Context, params json.RawMessage, a *toolArgs, client *clientInfoJSON, op *core.Op,
) {
	op.Agent = agentInfo(ctx, params, a, client)
	if app, _ := ctx.Value(antigravityCallKey{}).(*antigravityCall); app != nil && !app.joined {
		op.Agent.Harness = antigravity.Harness
		op.Agent.Surface = harnessenv.AntigravityApp
		op.NoProcess = true
		return
	}
	s.prepareHostedIdentity(ctx, params, op)
}
