// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import "encoding/json"

// staticDiscovery is shared by the daemon and an offline stdio bridge. This
// is a catalog, not a connection receipt or evidence about a board's state.
func staticDiscovery(method string, params json.RawMessage) map[string]any {
	caps := map[string]any{
		"tools":     map[string]any{"listChanged": true},
		"resources": map[string]any{"subscribe": true, "listChanged": true},
		"prompts":   map[string]any{},
	}
	result := map[string]any{"capabilities": caps, "serverInfo": serverBuildInfo(), "instructions": serverInstructions}
	if method == "initialize" {
		// Only the retained handshake era negotiates a session version.
		result["protocolVersion"] = negotiateLegacy(params)
		return result
	}
	caps["extensions"] = map[string]any{tasksExt: map[string]any{}}
	result["supportedVersions"] = supportedVersions
	return cacheable(result, ttlStatic, scopePublic)
}

func staticTools() map[string]any {
	return cacheable(map[string]any{"tools": agentTools()}, ttlStatic, scopePublic)
}

// BootstrapReply exposes only the compiled opening surface. Callers may use it
// when a board is absent or has not answered, never to hide a specific refusal.
// No engine, credential, session or board state is read or created here.
func BootstrapReply(line []byte) ([]byte, bool) {
	var req rpcRequest
	if json.Unmarshal(line, &req) != nil {
		return nil, false
	}
	var result map[string]any
	switch req.Method {
	case "server/discover", "initialize":
		result = staticDiscovery(req.Method, req.Params)
	case "tools/list":
		result = staticTools()
	default:
		return nil, false
	}
	if len(req.ID) == 0 {
		return nil, true // notifications have no reply
	}
	version := metaVersion(req.Params)
	rpcErr := validEnvelope(&req)
	if rpcErr == nil && version != "" && !supported(version) && req.Method != "server/discover" {
		rpcErr = &rpcError{
			Code: errUnsupportedProtocolVersion, Message: "unsupported protocol version",
			Data: map[string]any{"supported": supportedVersions, "requested": version},
		}
	}
	var reply map[string]any
	if rpcErr != nil {
		reply = map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": rpcErr}
	} else {
		// Private, uncached bootstrap evidence: the real board can have a
		// different catalog, and its instructions win on the next discovery.
		result["_meta"] = map[string]any{"com.dibs/bootstrap": true, "com.dibs/boardStatus": "not_answering"}
		if req.Method != "initialize" {
			result["ttlMs"], result["cacheScope"] = 0, scopePrivate
		}
		reply = map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": tagResult(result, version)}
	}
	encoded, _ := json.Marshal(reply)
	return encoded, true
}
