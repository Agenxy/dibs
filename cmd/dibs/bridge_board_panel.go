// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"io"
)

// The board panel can call back through the bridge with the same marker the
// managed schema accepts. Rewrite only the action field in the board tool's
// known output carriers. The caller still scans the complete encoded reply.
func managedBoardPanelReply(line, reply []byte, token string) []byte {
	in, ok := parseBridgeCredentialInput(line)
	if !ok || in.tool != "board" {
		return reply
	}
	envelope := decodeBoardPanelObject([]byte(reply))
	result, _ := envelope["result"].(map[string]any)
	meta, _ := result["_meta"].(map[string]any)
	panel, _ := meta["com.dibs/panel"].(map[string]any)
	if !replaceBoardActionToken(panel, token) {
		return reply
	}
	structured, _ := result["structuredContent"].(map[string]any)
	replaceBoardActionToken(structured, token)
	if detail, _ := in.args["detail"].(bool); detail {
		full, _ := structured["board"].(map[string]any)
		replaceBoardActionToken(full, token)
		replaceBoardDetailText(result, token)
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		return reply
	}
	return encoded
}

func decodeBoardPanelObject(raw []byte) map[string]any {
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&object) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return nil
	}
	return object
}

func replaceBoardActionToken(object map[string]any, token string) bool {
	value, _ := object["act_token"].(string)
	if !sameBridgeCredential(value, token) {
		return false
	}
	object["act_token"] = bridgeCredentialValue
	return true
}

func replaceBoardDetailText(result map[string]any, token string) {
	content, _ := result["content"].([]any)
	if len(content) != 1 {
		return
	}
	block, _ := content[0].(map[string]any)
	text, _ := block["text"].(string)
	if block["type"] != "text" {
		return
	}
	full := decodeBoardPanelObject([]byte(text))
	if !replaceBoardActionToken(full, token) {
		return
	}
	if raw, err := json.Marshal(full); err == nil {
		block["text"] = string(raw)
	}
}
