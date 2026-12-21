// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"encoding/json"
	"testing"
)

func TestCompiledBootstrapHasTheDaemonCatalogAndEra(t *testing.T) {
	for _, method := range []string{"server/discover", "initialize", "tools/list", "resources/list", "resources/templates/list", "prompts/list", "ping"} {
		for _, modern := range []bool{true, false} {
			params := map[string]any{"protocolVersion": "2025-06-18"}
			if modern {
				params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"}
			}
			line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "opening", "method": method, "params": params})
			if err != nil {
				t.Fatal(err)
			}
			raw, handled := BootstrapReply(line)
			var reply struct {
				ID     string         `json:"id"`
				Result map[string]any `json:"result"`
			}
			if !handled || json.Unmarshal(raw, &reply) != nil || reply.ID != "opening" || reply.Result == nil {
				t.Fatalf("invalid bootstrap: %s", raw)
			}
			if (reply.Result["resultType"] == "complete") != modern {
				t.Fatalf("bootstrap changed the request's era: %s", raw)
			}
			meta, _ := reply.Result["_meta"].(map[string]any)
			if meta["com.dibs/bootstrap"] != true || meta["com.dibs/boardStatus"] != "not_answering" {
				t.Fatalf("compiled discovery pretended to be a board connection: %s", raw)
			}
			if method == "tools/list" && FingerprintTools(reply.Result["tools"]) != ToolsFingerprint() {
				t.Fatal("bootstrap drifted from the daemon's compiled tool surface")
			}
			if (method == "server/discover" || method == "initialize") && reply.Result["instructions"] != serverInstructions {
				t.Fatal("bootstrap copied instead of sharing the daemon's instructions")
			}
			if method == "resources/list" && FingerprintTools(reply.Result["resources"]) != ResourcesFingerprint() {
				t.Fatal("bootstrap drifted from the daemon's static descriptors")
			}
			if method == "initialize" && reply.Result["protocolVersion"] != "2025-06-18" {
				t.Fatal("legacy initialization did not echo a supported requested version")
			}
		}
	}
}

func TestCompiledBootstrapCannotExecuteAndKeepsProtocolRefusals(t *testing.T) {
	if _, handled := BootstrapReply([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register"}}`)); handled {
		t.Fatal("bootstrap accepted a tool call")
	}
	if _, handled := BootstrapReply([]byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"dibs://board"}}`)); handled {
		t.Fatal("bootstrap fabricated resource content")
	}
	for _, line := range []string{
		`{"id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":[]}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01"}}}`,
	} {
		raw, handled := BootstrapReply([]byte(line))
		var reply map[string]any
		if !handled || json.Unmarshal(raw, &reply) != nil || reply["error"] == nil || reply["result"] != nil {
			t.Fatalf("bootstrap weakened a protocol refusal: %s", raw)
		}
	}
}
