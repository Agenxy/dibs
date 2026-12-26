// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
)

func TestBoundHumanReceivesRequestsAfterDaemonStart(t *testing.T) {
	account := engine.LegacyServingHumanNonce()
	other := "human:former-account-fixture"
	for _, tc := range []struct {
		name, selected, alternate string
	}{
		{"destination account", other, account},
		{"original account", account, other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
			selected, _, ask := seedHumanBindingJournal(t, dir, tc.selected, tc.alternate)
			preview := runHumanBindingPreview(t, home, dir, selected)
			out, err := runHumanBindingDaemon(t, home, dir, "-bind-human", selected, "-human-binding-cut", preview["cut"].(string))
			if err != nil || !strings.Contains(out, `"ok":true`) {
				t.Fatalf("bind before daemon start: %v, %s", err, out)
			}
			addr, stop, _ := qStartBoardCaptured(t, dir, "DIBS_NOTIFY=off")
			delivered := sendBindingFixtureRequest(t, addr)
			stop()
			assertReplayedHumanBinding(t, dir, selected, ask)
			assertReplayedHumanBinding(t, dir, selected, delivered)
		})
	}
}

func sendBindingFixtureRequest(t *testing.T, addr string) uint64 {
	t.Helper()
	payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send","arguments":{` +
		`"token":"sender-fixture","to":"human","type":"request","body":"check the operator mailbox"}}}`)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", qFixtureSecret)
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var envelope struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil || resp.StatusCode != http.StatusOK ||
		len(envelope.Result.Content) != 1 {
		t.Fatalf("send through the serving daemon failed: HTTP %d, %v", resp.StatusCode, err)
	}
	if envelope.Result.IsError {
		t.Fatalf("send to the operator refused: %s", envelope.Result.Content[0].Text)
	}
	var result struct {
		Serial uint64 `json:"msg_serial"`
	}
	if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &result); err != nil || result.Serial == 0 {
		t.Fatalf("send returned no durable serial: %v", err)
	}
	return result.Serial
}
