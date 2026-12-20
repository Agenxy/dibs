// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import "encoding/json"

// Persist selection only after the production reply proves register succeeded.
// A refusal from an old daemon or a lost/damaged reply never mints a fallback.
// The returned housekeeping runs only AFTER stdout has flushed this reply.
func rememberRegistrationNonce(line, reply []byte) func() {
	if toolNameOf(line) != "register" || agentTokenIn(reply) == "" || agentIDIn(reply) == "" {
		return nil
	}
	var call struct {
		Params struct {
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &call) != nil {
		return nil
	}
	args := call.Params.Arguments
	scope := registrationNonceScope(map[string]any{"_meta": call.Params.Meta})
	name, _ := args["name"].(string)
	if name == "" || scope == "" {
		return nil
	}
	name = nonceCacheName(name, scope)
	nonce, _ := args["nonce"].(string)
	if group, ok := args["recovery_nonces"].([]any); ok {
		var result struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if json.Unmarshal(reply, &result) != nil || len(result.Result.Content) != 1 {
			return nil
		}
		var chosen struct {
			Index *int `json:"recovery_nonce_index"`
		}
		if json.Unmarshal([]byte(result.Result.Content[0].Text), &chosen) != nil || chosen.Index == nil ||
			*chosen.Index < 0 || *chosen.Index >= len(group) {
			return nil
		}
		nonce, _ = group[*chosen.Index].(string)
	}
	recordNonce(projectKey(args), name, nonce, scope, false)
	return func() { maintainAcceptedNonceScope(name) }
}
