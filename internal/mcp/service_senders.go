// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

func prepareServiceRequest(ctx context.Context, req *rpcRequest) (context.Context, *rpcError) {
	switch req.Method {
	case "server/discover", "initialize", "ping", "tools/list", "tools/call", "notifications/initialized":
	default:
		return ctx, rpcErrFrom(core.ServiceScopeError())
	}
	var params struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	_ = json.Unmarshal(req.Params, &params)
	for key := range params.Meta {
		if strings.HasPrefix(key, "com.dibs/") {
			return ctx, rpcErrFrom(core.ServiceScopeError())
		}
	}
	return ctx, nil
}

// A service has a deliberately separate catalog and dispatcher. It cannot
// inherit a future agent tool, UI projection, mailbox side effect or task.
func (s *Server) dispatchService(ctx context.Context, req *rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "server/discover", "initialize":
		res := map[string]any{
			"capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo":   serverBuildInfo(),
			"instructions": "Notify-only service: send to minted recipient IDs. No reads or agent lifecycle.",
		}
		if req.Method == "initialize" {
			res["protocolVersion"] = negotiateLegacy(req.Params)
		} else {
			res["supportedVersions"] = supportedVersions
			res["cacheScope"] = scopePrivate
		}
		return res, nil
	case "tools/list":
		b := newToolSchemas()
		return map[string]any{"tools": []map[string]any{{
			"name": "send", "description": "Send one plain notify to a minted stable recipient ID.",
			"annotations": toolAnnotations("send"),
			"inputSchema": b.obj(map[string]any{
				"to": b.tok, "type": map[string]any{"type": "string", "enum": []string{"notify"}},
				"body": b.tok, "op_id": b.tok,
				"priority": map[string]any{"type": "string", "enum": []string{"low", "normal", "high", "urgent"}},
			}, "to", "type", "body"),
		}}}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/call":
		return s.callServiceNotify(ctx, req.Params)
	default:
		return nil, rpcErrFrom(core.ServiceScopeError())
	}
}

func (s *Server) callServiceNotify(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	args, err := serviceNotifyArguments(params)
	if err != nil {
		return serviceToolResult(nil, err), nil
	}
	res, err := s.eng.ServiceNotify(ctx, args.To, args.Body, args.Priority, args.OpID)
	return serviceToolResult(res, err), nil
}

type serviceNotifyArgs struct {
	To       string `json:"to"`
	Type     string `json:"type"`
	Body     string `json:"body"`
	Priority string `json:"priority"`
	OpID     string `json:"op_id"`
}

// Execution and timeout receipts consume exactly the same accepted evidence.
// unstring repairs fields INSIDE an object, not a quoted whole arguments blob.
func serviceNotifyArguments(params json.RawMessage) (serviceNotifyArgs, error) {
	var args serviceNotifyArgs
	var call toolCallParams
	if err := json.Unmarshal(params, &call); err != nil {
		return args, core.ServiceScopeError()
	}
	if call.Name != "send" {
		return args, core.ServiceScopeError()
	}
	raw := unstring(call.Args)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return args, core.ServiceScopeError()
	}
	for key := range fields {
		switch key {
		case "to", "type", "body", "priority", "op_id":
		default:
			return args, core.ServiceScopeError()
		}
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Type != core.MsgNotify {
		return args, core.ServiceScopeError()
	}
	return args, nil
}

func serviceToolResult(res core.Result, err error) map[string]any {
	failed := err != nil
	if err != nil {
		var ce *core.Error
		if errors.As(err, &ce) {
			res = core.Result{"code": ce.Code, "message": ce.Msg, "hint": ce.Hint}
		} else {
			res = core.Result{"code": "E_INTERNAL", "message": err.Error(), "hint": core.ReportHint}
		}
	}
	body, _ := json.Marshal(res)
	return map[string]any{"isError": failed, "content": []map[string]any{{"type": "text", "text": string(body)}}}
}
