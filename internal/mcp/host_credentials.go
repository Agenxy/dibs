// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

func prepareRequestAuthority(ctx context.Context, req *rpcRequest) (context.Context, *rpcError) {
	if _, service := engine.ServicePrincipalFrom(ctx); service {
		return prepareServiceRequest(ctx, req)
	}
	p, scoped := engine.HostPrincipalFrom(ctx)
	if !scoped {
		return prepareInvitedRequest(ctx, req)
	}
	if asserted := metaHost(req.Params); metaHostless(req.Params) || asserted != "" && asserted != p.HostID {
		return ctx, rpcErrFrom(core.HostScopeError())
	}
	switch req.Method {
	case CredentialRotationMethod, CredentialConfirmationMethod,
		"initialize", "server/discover", "ping", "tools/list", "tools/call",
		"notifications/initialized",
		"notifications/cancelled", "resources/list", "resources/templates/list", "resources/read",
		"prompts/list", "prompts/get", "subscriptions/listen", "tasks/get", "tasks/update", "tasks/cancel":
		var params struct {
			Meta map[string]any `json:"_meta"`
		}
		_ = json.Unmarshal(req.Params, &params)
		token, _ := params.Meta[metaTokenKey].(string)
		return engine.WithHostAgentToken(ctx, token), nil
	default:
		return ctx, &rpcError{
			Code: -32602, Message: "method unavailable to joined hosts",
			Data: hint("use tools/call for agent coordination or subscriptions/listen for streaming"),
		}
	}
}

func prepareJoinedHostTool(ctx context.Context, name string, a *toolArgs) (context.Context, error) {
	if _, scoped := engine.HostPrincipalFrom(ctx); !scoped {
		return ctx, nil
	}
	switch name {
	case "register", "resume", "check_in", "update", "heartbeat", "sign_off",
		"declare", "undeclare", "send", "put_blob", "get_blob", "upload", "download", "read_mail", "respond",
		"ack", "inbox", "mail_history", "claim", "release", "events_since", "await_events", "board",
		"create_project", "join_project", "leave_project", "decline_project", "publish_project_charter", "list_projects",
		"open_space", "join_space", "leave_space", "read_space", "post", "watch_space", "ack_announcement",
		"bind_session", "vouch_child", "queue_update", "hook_poll":
	default:
		return ctx, &core.Error{
			Code: "E_HOST_SCOPE", Msg: "tool is unavailable to joined hosts",
			Hint: "use agent-scoped coordination tools; ask the hub operator for local or administrative actions",
		}
	}
	if joinedHostCarriesAuthority(name, a) {
		return ctx, core.HostScopeError()
	}
	if name == "put_blob" && a.Path != "" || name == "get_blob" && a.As == "path" {
		return ctx, &core.Error{
			Code: "E_HOST_SCOPE", Msg: "joined hosts cannot access hub-local paths",
			Hint: "send bytes with put_blob data or read them with get_blob as inline",
		}
	}
	if name == "get_blob" {
		a.As = "inline"
	}
	return engine.WithHostAgentToken(ctx, a.Token), nil
}

// joinedHostCarriesAuthority reports a call that would exercise authority a
// joined host does not have. An adoption ASK is allowed: it is how an agent
// that moved to this host keeps its old mailbox, since its nonce cannot follow
// it here (a joined host may not act for an identity recorded on another
// host). The ask carries no authority. The coordinator's or human's approve on
// the hub does, and a joined host cannot issue that (core
// hostResponseGrantsAuthority). recover_from, grant and merge carry authority
// without such an approval, so they stay refused.
func joinedHostCarriesAuthority(name string, a *toolArgs) bool {
	adoptionAsk := name == "send" && a.Adopt != "" && a.Type == core.MsgRequest
	return a.RecoverFrom != "" || a.Grant != "" || a.Adopt != "" && !adoptionAsk || a.Merge != nil
}
