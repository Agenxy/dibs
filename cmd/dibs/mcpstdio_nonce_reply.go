// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"log/slog"
	"strings"
)

// The caller's original nonce or candidate list is observed before the bridge
// adds remembered credentials. Keep that distinction local to this request.
type statedRegisterNonce struct{}

type recoveryCacheAdvice struct {
	note  string
	nonce string // caller-only legacy recovery field, never part of the note
}

// Persist selection only after the production reply proves register succeeded.
// A refusal from an old daemon or a lost/damaged reply never mints a fallback.
// Save advice belongs only in the harness copy; housekeeping runs after flush.
func rememberRegistrationNonce(line, reply []byte, pinned string, stated bool) (recoveryCacheAdvice, func()) {
	if toolNameOf(line) != "register" || !matchingCredentialReply(line, reply) ||
		agentTokenIn(reply) == "" || agentIDIn(reply) == "" {
		return recoveryCacheAdvice{}, nil
	}
	var call struct {
		Params struct {
			Arguments map[string]any `json:"arguments"`
			Meta      map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &call) != nil {
		return recoveryCacheAdvice{}, nil
	}
	args := call.Params.Arguments
	scope := registrationNonceScope(map[string]any{"_meta": call.Params.Meta})
	name, _ := args["name"].(string)
	project := projectKey(args)
	if name == "" || scope == "" || project == "" {
		return recoveryCacheAdvice{}, nil
	}
	nonce, usingPin, grouped := registrationRecoveryValue(args, reply, pinned)
	if grouped && nonce == "" {
		return recoveryCacheAdvice{}, nil
	}
	cacheName := nonceCacheName(name, scope)
	var err error
	if usingPin || (stated && !grouped) {
		_, err = scopedNoncePlan(project, name, scope, nonce)
	} else {
		err = recordNonce(project, cacheName, nonce, scope)
	}
	if err != nil {
		// This diagnostic deliberately carries no argument, response, path
		// or underlying error. Keep recovery credentials in the result.
		slog.Warn("registration succeeded but the recovery cache could not be updated")
		return registrationCacheAdvice(nonce, stated, usingPin, grouped), nil
	}
	return recoveryCacheAdvice{}, func() { maintainAcceptedNonceScope(cacheName) }
}

func registrationRecoveryValue(args map[string]any, reply []byte, pin string) (nonce string, pinned, grouped bool) {
	if group, ok := args["recovery_nonces"].([]any); ok {
		return selectedRecoveryNonce(reply, group), false, true
	}
	if nonce, _ := args["nonce"].(string); nonce != "" {
		return nonce, false, false
	}
	pin = strings.TrimSpace(pin)
	return pin, pin != "", false
}

func registrationCacheAdvice(nonce string, stated, pinned, grouped bool) recoveryCacheAdvice {
	const intro = "Registration succeeded. The bridge could not save this session's recovery nonce. "
	switch {
	case nonce == "":
		return recoveryCacheAdvice{note: "Registration succeeded. The bridge could not save recovery information. " +
			"Keep the returned credentials and ask the coordinator to help recover this mailbox if needed."}
	case pinned:
		return recoveryCacheAdvice{note: intro + "Keep the pinned recovery value in your harness configuration. " +
			"If you supply it explicitly, use that same value as nonce the next time you register."}
	case stated && grouped:
		return recoveryCacheAdvice{note: intro + "Keep the value at recovery_nonce_index in the supplied list. " +
			"Use that same value as nonce the next time you register."}
	case stated:
		return recoveryCacheAdvice{note: intro + "Keep the supplied value and use the same value as nonce " +
			"the next time you register."}
	default:
		return recoveryCacheAdvice{note: intro + "Keep the nonce field in this reply private and supply that same " +
			"value as nonce the next time you register.", nonce: nonce}
	}
}

func withRecoveryCacheAdvice(reply []byte, advice recoveryCacheAdvice) []byte {
	if advice.note == "" {
		return reply
	}
	message := decodeVersionObject(reply)
	result, _ := message["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if result["isError"] == true || len(content) == 0 {
		return reply
	}
	block, _ := content[0].(map[string]any)
	raw, _ := block["text"].(string)
	payload := decodeVersionObject([]byte(raw))
	if payload == nil {
		return reply
	}
	if previous, _ := payload["recovery_cache_note"].(string); previous != "" {
		advice.note = previous + " " + advice.note
	}
	payload["recovery_cache_note"] = advice.note
	if advice.nonce != "" && payload["nonce"] == nil {
		payload["nonce"] = advice.nonce
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return reply
	}
	block["text"] = string(body)
	encoded, err := json.Marshal(message)
	if err != nil {
		return reply
	}
	return encoded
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
