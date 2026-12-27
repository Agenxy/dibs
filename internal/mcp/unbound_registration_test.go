// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestExitedUnboundRegistrationReportsRecovery(t *testing.T) {
	const worker, sender, placeholder = "unbound-worker", "coordinator", "host-424242"
	prober := &contactProber{}
	prober.alive.Store(true)
	srv, eng, _ := newServerWithProber(t, prober)
	notices, detach, relayAttachErr := eng.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	defer detach()

	reg := toolCallWithMeta(t, srv, "register", map[string]any{
		"name": worker, "nonce": "fixture-worker", "kind": "persistent",
		"pid": 424242, "harness": "shell-client", "session_id": placeholder,
	}, map[string]any{SurfaceMetaKey: harnessenv.ClaudeDesktop})
	if reg["token"] == nil || reg["__is_error"] == true {
		t.Fatalf("setup: register worker: %v", reg)
	}
	lead := sendNoteCall(t, srv, "register", map[string]any{"name": sender})
	if lead["token"] == nil {
		t.Fatalf("setup: register coordinator: %v", lead)
	}
	if r, err := eng.GrantRole(t.Context(), sender, core.RoleCoordinator); err != nil || r["error"] != nil {
		t.Fatalf("setup: grant coordinator: %v / %v", r, err)
	}
	if row := aliasRow(t, eng, worker); row["proc_alive"] != true || row["status"] != core.StatusActive {
		t.Fatalf("setup: live unbound process should be active: %v", row)
	}
	prober.alive.Store(false)

	assertRecovery := func(surface string, value any) {
		t.Helper()
		hint, _ := value.(string)
		for _, text := range []string{"No harness session is bound", "registering process exited", "saved nonce", "bind_session"} {
			if !strings.Contains(hint, text) {
				t.Errorf("%s lacks %q in its recovery hint: %q", surface, text, hint)
			}
		}
		if strings.Contains(hint, placeholder) {
			t.Errorf("%s presented the process placeholder as a usable address: %q", surface, hint)
		}
	}
	check := func(surface string, row map[string]any) {
		t.Helper()
		if got := fmt.Sprint(row["status"]); got != "unreachable" {
			t.Errorf("%s status = %q, want unreachable", surface, got)
		}
		assertRecovery(surface, row["wake"])
	}
	row := aliasRow(t, eng, worker)
	if row["proc_alive"] != false || row["resumable"] != nil {
		t.Fatalf("setup: recorded process did not exit without leaving a binding: %v", row)
	}
	check("full board", row)
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			cp := toolCallOn(t, srv, version, "check_in", map[string]any{"token": lead["token"]})
			found := false
			for _, agent := range asMaps(asMap(cp["board"])["agents"]) {
				if agent["id"] == worker {
					check("compact board "+version, agent)
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("setup: compact board omitted %s: %v", worker, cp)
			}
			diag := toolCallOn(t, srv, version, "diagnose_wake", map[string]any{"token": lead["token"], "agent": worker})
			if diag["session"] != placeholder || diag["thread"] != "" {
				t.Fatalf("setup: diagnostics did not see the placeholder binding: %v", diag)
			}
			check("diagnose_wake "+version, diag)
		})
	}

	// Use the ordinary dormant transition to make this fresh fixture eligible
	// for the normal contact path without waiting out the activity grace.
	aliasSweep(t, eng, worker)
	sent := sendNoteCall(t, srv, "send", map[string]any{
		"token": lead["token"], "to": worker, "type": "request", "priority": "high", "body": "fixture private body",
	})
	if sent["msg_serial"] == nil {
		t.Fatalf("setup: real send did not queue mail: %v", sent)
	}
	assertRecovery("send receipt", sent["note"])
	select {
	case n := <-notices:
		if n.Type != "contact" || n.Contact == nil || n.Contact.Recipient != worker {
			t.Fatalf("setup: received the wrong human notice: %+v", n)
		}
		assertRecovery("contact notice", n.Contact.OpenHint)
		if n.Contact.OpenURL != "" || strings.Contains(n.Contact.OpenHint, "fixture private body") {
			t.Errorf("contact contains an invented URL or private content: %+v", n.Contact)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("setup: real send did not reach the human relay")
	}

	const session = "cabf286d-a5ca-41c3-8794-7b8a73eddcdc"
	bound := sendNoteCall(t, srv, "bind_session", map[string]any{"token": reg["token"], "session_id": session})
	if bound["session_id"] != session {
		t.Fatalf("setup: bind_session did not attach the harness session: %v", bound)
	}
	if row := aliasRow(t, eng, worker); row["resumable"] != true || row["status"] == core.StatusUnreachable ||
		strings.Contains(fmt.Sprint(row["wake"]), "No harness session is bound") {
		t.Errorf("the new binding inherited the exited registration diagnosis: %v", row)
	}
}
