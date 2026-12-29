// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
)

func TestVerifiedClaudePromptCreditsOnlyTheExactSocketText(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	for _, name := range []string{"exact", "quoted notice", "exact abbreviated"} {
		exact := name != "quoted notice"
		t.Run(name, func(t *testing.T) {
			f, lines := nativeMailboxFixture(t, true)
			seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "peer-prompt-seat"})
			sender := f.direct(t, "register", map[string]any{"name": "peer-prompt-sender", "nonce": "synthetic-peer-prompt-sender"})
			id := seat["agent_id"].(string)
			waitRecoverySelfWake(t, f, id)
			body := "peer-prompt-fyi"
			if name == "exact abbreviated" {
				body += strings.Repeat(" text", 420) + " tail marker"
			}
			mail := f.direct(t, "send", map[string]any{"token": sender["token"], "to": id, "type": "notify", "body": body})
			assertCustodyCall(t, mail, true)
			wire := collect(lines, 2, 2*time.Second)
			if len(wire) != 2 {
				t.Fatalf("setup: got %d frames for offered socket notice", len(wire))
			}
			var frame struct{ Message struct{ Content string } }
			if err := json.Unmarshal([]byte(wire[1]), &frame); err != nil || !strings.Contains(frame.Message.Content, "peer-prompt-fyi") {
				t.Fatalf("setup: socket was missing the FYI: %v", err)
			}
			if name == "exact abbreviated" && (strings.Contains(frame.Message.Content, "tail marker") || !strings.Contains(frame.Message.Content, "read_mail(")) {
				t.Fatal("setup: the socket should carry only a partial FYI")
			}
			prompt := frame.Message.Content
			if !exact {
				prompt = "I quote this older notice:\n" + prompt
			}
			opts := replacementHookOptions{prompt: prompt}
			if out := replacementFixtureHook(t, f, "01a10520-0000-7000-8000-000000000099", "UserPromptSubmit", opts); len(out) != 0 {
				t.Fatalf("a hook from another session could read the current offer: %v", out)
			}
			out := replacementFixtureHook(t, f, recoveryFixtureThread, "UserPromptSubmit", opts)
			if exact && len(out) != 0 {
				t.Errorf("matching prompt added the same mail again: %v", out)
			}
			if !exact && !strings.Contains(string(marshalFixtureResult(t, out)), "read_mail(") {
				t.Errorf("a nonmatching prompt lost the passive reference: %v", out)
			}
			all, err := f.eng.AllMessages(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range all["messages"].([]*core.Message) {
				if item.Serial == uint64(mail["msg_serial"].(float64)) {
					found = !item.Consumed && item.Body == body
				}
			}
			if !found {
				t.Fatal("the retained FYI changed after local text comparison")
			}
		})
	}
}

func TestVerifiedClaudePromptKeepsFallbackAfterOfferTimeout(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f, _ := nativeMailboxFixture(t, false)
	seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "peer-prompt-timeout"})
	if seat["agent_id"] == nil {
		t.Fatal("setup: no saved mailbox")
	}
	polls := make(chan []byte, 1)
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if methodOf(body) == mcp.NativeHookOfferMethod {
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		polls <- body
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	f.nativeHookAPI.Store(&handler)
	opts := replacementHookOptions{prompt: "synthetic timed-out lookup"}
	replacementFixtureHook(t, f, recoveryFixtureThread, "UserPromptSubmit", opts)
	select {
	case body := <-polls:
		if methodOf(body) != mcp.NativeHookPollMethod || strings.Contains(string(body), "offer_identity") {
			t.Fatal("fallback poll credited an offer after its lookup timed out")
		}
	default:
		t.Fatal("offer lookup exhausted the deadline for the normal hook poll")
	}
}
