// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

func TestSendContactRequiresASessionOrHarness(t *testing.T) {
	for _, mode := range []string{"guest without a reader", "guest that read mail", "guest with a harness that read mail", "local seat with a session", "local seat without a binding"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			srv, eng, stop := restartableQueueServer(t, dir)
			sender := sendNoteCall(t, srv, "register", map[string]any{"name": "sender", "nonce": "fixture-sender-nonce"})
			const recipient = "fixture-recipient"
			args := map[string]any{"name": recipient, "nonce": "fixture-receiver-nonce", "kind": "persistent"}
			if strings.HasPrefix(mode, "local seat") {
				if mode == "local seat with a session" {
					args["session_id"] = "fixture-session"
				}
				sendNoteCall(t, srv, "register", args)
			} else {
				guest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx := engine.WithInvitation(r.Context(), engine.Invitation{Name: recipient, IssuedBy: core.HumanActor})
					srv.Config.Handler.ServeHTTP(w, r.WithContext(ctx))
				}))
				defer guest.Close()
				if mode == "guest with a harness that read mail" {
					args["harness"] = "fixture-terminal"
				}
				registered := sendNoteCall(t, guest, "register", args)
				if registered["agent_id"] != recipient || registered["token"] == nil {
					t.Fatalf("setup: invited registration failed: %v", registered)
				}
				if strings.HasSuffix(mode, "that read mail") {
					const body = "fixture mail read before disconnect"
					sendNoteCall(t, srv, "send", map[string]any{
						"token": sender["token"], "to": recipient, "type": "notify", "body": body,
					})
					inbox := sendNoteCall(t, guest, "inbox", map[string]any{"token": registered["token"]})
					if !strings.Contains(fmt.Sprint(inbox["messages"]), body) {
						t.Fatalf("setup: guest did not receive the seed mail: %v", inbox["messages"])
					}
				}
			}
			aliasSweep(t, eng, recipient)
			stop()
			srv, eng, _ = restartableQueueServer(t, dir)
			events, unsubscribe := eng.Subscribe(0)
			defer unsubscribe()
			sent := sendNoteCall(t, srv, "send", map[string]any{
				"token": sender["token"], "to": recipient, "type": "request", "priority": "high", "body": "fixture request",
			})
			serial, ok := sent["msg_serial"].(float64)
			if !ok {
				t.Fatalf("setup: request was not stored: %v", sent)
			}
			wantContact := mode == "guest with a harness that read mail" || mode == "local seat with a session"
			note := fmt.Sprint(sent["note"])
			noSession := strings.Contains(note, "no reachable session") ||
				strings.Contains(note, "no session and no recorded mail reads")
			hasReadAdvice := noSession && strings.Contains(note, "send to another")
			if hasReadAdvice == wantContact {
				t.Errorf("incorrect send-time routing advice: %q", note)
			}
			waitForRecipientContact(t, events, recipient, uint64(serial), wantContact)
			human, err := eng.PendingForHuman(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := len(human) > 0; got != wantContact {
				t.Errorf("person contact for %s = %v, want %v", mode, got, wantContact)
			}
			st := readStopLedger(t, dir)
			m := st.Messages[uint64(serial)]
			if m == nil || m.State != core.MsgStatePending {
				t.Fatalf("expected an unread request in the original mailbox: %v", m)
			}
			if got := m.ContactEscalatedAt != 0; got != wantContact {
				t.Errorf("ledgered contact for %s = %v, want %v", mode, got, wantContact)
			}
		})
	}
}

// The send receipt precedes the wake batch. Observe its actual contact event
// and allow more than the batch window for the case that must stay quiet.
func waitForRecipientContact(t *testing.T, events <-chan core.Event, recipient string, serial uint64, want bool) {
	t.Helper()
	timeout := 750 * time.Millisecond
	if want {
		timeout = 3 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case ev := <-events:
			if ev.Type == "contact.escalated" && ev.Agent == recipient && ev.Data["msg_serial"] == serial {
				if !want {
					t.Error("a seat with no reachable session escalated contact")
				}
				return
			}
		case <-timer.C:
			if want {
				t.Error("a previously reachable seat produced no contact event")
			}
			return
		}
	}
}
