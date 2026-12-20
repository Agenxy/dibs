// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"log/slog"
)

// The original tool argument is observed before adding a remembered nonce.
// Keep that distinction local to this request.
type statedRegisterNonce struct{}

// Persist selection only after the production reply proves register succeeded.
// A refusal from an old daemon or a lost/damaged reply never mints a fallback.
// The returned housekeeping runs only AFTER stdout has flushed this reply.
func rememberRegistrationNonce(line, reply []byte, pinned string, stated bool) func() {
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
	project := projectKey(args)
	nonce, _ := args["nonce"].(string)
	if nonce == "" {
		nonce = pinned
	}
	if group, ok := args["recovery_nonces"].([]any); ok {
		nonce = selectedRecoveryNonce(reply, group)
		if nonce == "" {
			return nil
		}
	}
	if (stated || pinned != "") && nonce != "" {
		if _, err := scopedNoncePlan(project, name, scope, nonce); err != nil {
			slog.Warn("registration succeeded but the recovery choice could not be saved; "+
				"supply the same nonce when registering again", "err", err)
		}
	} else {
		recordNonce(project, nonceCacheName(name, scope), nonce, scope, false)
	}
	return func() { maintainAcceptedNonceScope(nonceCacheName(name, scope)) }
}

func selectedRecoveryNonce(reply []byte, group []any) string {
	var result struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &result) != nil || len(result.Result.Content) != 1 {
		return ""
	}
	var chosen struct {
		Index *int `json:"recovery_nonce_index"`
	}
	if json.Unmarshal([]byte(result.Result.Content[0].Text), &chosen) != nil || chosen.Index == nil ||
		*chosen.Index < 0 || *chosen.Index >= len(group) {
		return ""
	}
	nonce, _ := group[*chosen.Index].(string)
	return nonce
}
