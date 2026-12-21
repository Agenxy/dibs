// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestRPCLogKeepsHandshakeAndToolCredentialsOutOfDiagnostics(t *testing.T) {
	var output bytes.Buffer
	priorLogger, priorLogRPC := slog.Default(), logRPC
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	logRPC = true
	t.Cleanup(func() {
		logRPC = priorLogRPC
		slog.SetDefault(priorLogger)
	})
	const private = "synthetic-credential-in-rpc-fixture"
	request, err := http.NewRequest("POST", "http://127.0.0.1/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+private)
	request.Header.Set(agentNonceHeader, private)
	server := new(Server)
	for method, params := range map[string]string{
		"initialize":      "{\"clientInfo\":{\"name\":\"fixture\"},\"_meta\":{\"private\":\"" + private + "\"}}",
		"server/discover": "{\"_meta\":{\"private\":\"" + private + "\"}}",
		"tools/call":      "{\"name\":\"register\",\"arguments\":{\"nonce\":\"" + private + "\"}}",
	} {
		server.logRequest(request, &rpcRequest{Method: method, Params: json.RawMessage(params)})
	}
	if strings.Contains(output.String(), private) {
		t.Fatal("RPC diagnostics included credential-shaped data")
	}
	for _, want := range []string{"method=initialize", "method=server/discover", "tool=register"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("RPC diagnostics lost %s", want)
		}
	}
}
