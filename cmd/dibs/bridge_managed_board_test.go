// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

func TestManagedBoardKeepsPanelActionsAndCredentialsPrivate(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	for _, ui := range []bool{true, false} {
		name := "plain host"
		if ui {
			name = "panel host"
		}
		t.Run(name, func(t *testing.T) {
			f := newRecoveryStdioMode(t, "", "", true)
			t.Setenv("HOME", f.dir)
			opening := map[string]any{
				"protocolVersion": "2025-11-25",
				"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
			}
			if ui {
				opening["capabilities"] = map[string]any{
					"extensions": map[string]any{"io.modelcontextprotocol/ui": map[string]any{}},
				}
			}
			assertCustodyOpening(t, f.exchange("initialize", opening), true)
			seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "managed-panel-seat"})
			assertCustodyCall(t, seat, true)
			saved := savedRecoveryCredential(t, f, "managed-panel-seat")
			if saved.Agent == "" || saved.Token == "" || saved.Nonce == "" {
				t.Fatal("setup: bridge did not save a managed seat")
			}
			for _, detail := range []bool{false, true} {
				reply := managedBoardWire(t, f, map[string]any{"detail": detail})
				if credentialLiteralIn(reply, saved.Token) || credentialLiteralIn(reply, saved.Nonce) {
					t.Fatal("managed credential escaped in a board reply")
				}
				checkBoardActionMarker(t, reply, bridgeCredentialValue, detail, ui)
			}
			checkManagedBoardActions(t, f, saved.Agent)
			explicit := custodyFixtureCall(t, f, "register", map[string]any{"name": "explicit-panel-seat", "nonce": "fixture-panel-explicit"})
			token, _ := explicit["token"].(string)
			if token == "" || explicit["agent_id"] == saved.Agent {
				t.Fatal("setup: missing separate explicit seat")
			}
			reply := managedBoardWire(t, f, map[string]any{"detail": true, "token": token})
			checkBoardActionMarker(t, reply, token, true, ui)
			if ui {
				checkManagedBoardRefusesRecoveryData(t, f, saved.Token, saved.Nonce)
			}
		})
	}
}

func checkManagedBoardRefusesRecoveryData(t *testing.T, f *recoveryStdio, token, nonce string) {
	t.Helper()
	// Mock a daemon reply that inadvertently adds saved recovery data next
	// to a valid panel binding. The request still uses the real managed bridge.
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Dibs-Agent-Nonce") != "" {
			t.Error("an ordinary board request forwarded its saved recovery nonce")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{
			"_meta":             map[string]any{"com.dibs/panel": map[string]any{"act_token": token}},
			"structuredContent": map[string]any{"act_token": token, "diagnostic": nonce},
		}})
	})
	f.boardAPI.Store(&handler)
	reply := managedBoardWire(t, f, map[string]any{"detail": true})
	if credentialLiteralIn(reply, nonce) || !strings.Contains(string(reply), "bridge withheld the answer") {
		t.Fatal("the managed board returned an unrelated occurrence of its saved nonce")
	}
}

func managedBoardWire(t *testing.T, f *recoveryStdio, args map[string]any) []byte {
	t.Helper()
	folder := principalDirectory(f.dir)
	lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
	if !ok || len(stampPrincipalInput(folder, recoveryFixtureThread, lane, "board", "", args, time.Now())) == 0 {
		t.Fatal("setup: could not prove the native board caller")
	}
	return f.exchange("tools/call", map[string]any{"name": "board", "arguments": args})
}

func checkBoardActionMarker(t *testing.T, wire []byte, want string, detail, ui bool) {
	t.Helper()
	var reply struct {
		Result struct {
			Meta       map[string]map[string]any `json:"_meta"`
			Structured map[string]any            `json:"structuredContent"`
			Content    []struct{ Text string }
		}
	}
	if err := json.Unmarshal(wire, &reply); err != nil || len(reply.Result.Content) != 1 {
		t.Fatal("managed stdio board did not return a board result")
	}
	if reply.Result.Meta["com.dibs/panel"]["act_token"] != want || reply.Result.Structured["act_token"] != want {
		t.Fatal("the panel metadata and structured bootstrap must use the correct action credential")
	}
	switch {
	case detail:
		var data map[string]any
		if json.Unmarshal([]byte(reply.Result.Content[0].Text), &data) != nil || data["act_token"] != want || data["board"] == nil {
			t.Fatal("the full text board lost its action marker or contents")
		}
		full, _ := reply.Result.Structured["board"].(map[string]any)
		if full["act_token"] != want {
			t.Fatal("the structured detail copy lost its action marker")
		}
	case !ui && !strings.Contains(reply.Result.Content[0].Text, "managed-panel-seat"):
		t.Fatal("plain host did not receive its text board")
	case ui && reply.Result.Structured["board"] == nil:
		t.Fatal("panel host did not receive the structured board")
	}
}

func checkManagedBoardActions(t *testing.T, f *recoveryStdio, agent string) {
	t.Helper()
	sender := f.direct(t, "register", map[string]any{"name": "panel-mail-sender", "nonce": "fixture-panel-sender"})
	if sender["token"] == nil {
		t.Fatal("setup: missing sender")
	}
	for _, action := range []struct{ kind, tool, disposition, state string }{
		{"question", "respond", "answer", "answered"}, {"request", "respond", "approve", "approved"}, {"notify", "ack", "", "acked"},
	} {
		mail := f.direct(t, "send", map[string]any{"token": sender["token"], "to": agent, "type": action.kind, "body": "test panel action"})
		assertCustodyCall(t, mail, true)
		args := map[string]any{"token": bridgeCredentialValue, "msg_serial": mail["msg_serial"]}
		if action.disposition != "" {
			args["disposition"] = action.disposition
			args["body"] = "panel reply"
		}
		got := custodyFixtureCall(t, f, action.tool, args)
		assertCustodyCall(t, got, true)
		read := f.direct(t, "read_mail", map[string]any{"token": sender["token"], "msg_serial": mail["msg_serial"], "include_body": true})
		envelope, _ := read["message"].(map[string]any)
		if envelope["state"] != action.state {
			t.Errorf("panel %s did not settle the sender's %s: %v", action.tool, action.kind, envelope["state"])
		}
	}
}

func TestManagedBoardStillWithholdsUnrelatedSavedCredentialFields(t *testing.T) {
	const token, nonce = "secret-board-caller-fixture", "secret-board-recovery-fixture"
	call := bridgeCredentialCall{token: token, nonce: nonce}
	line := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"board","arguments":{"detail":true}}}`)
	for _, place := range []string{"unrelated token", "nonce", "trailing text"} {
		t.Run(place, func(t *testing.T) {
			text := `{"act_token":"` + token + `","board":{}}`
			structured := map[string]any{"act_token": token}
			switch place {
			case "unrelated token":
				structured["other"] = map[string]any{"act_token": token}
			case "nonce":
				structured["nonce"] = nonce
			case "trailing text":
				text += " " + token
			}
			raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{
				"_meta":             map[string]any{"com.dibs/panel": map[string]any{"act_token": token}},
				"structuredContent": structured,
				"content":           []map[string]any{{"type": "text", "text": text}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			got := call.publicReply(line, raw, "", "the board did not accept the managed call")
			if credentialLiteralIn(got, token) || credentialLiteralIn(got, nonce) ||
				!strings.Contains(string(got), "bridge withheld the answer") {
				t.Fatalf("%s bypassed the managed credential reply fence", place)
			}
		})
	}
}
