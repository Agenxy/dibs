// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package mcp

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestVouchedChildUsesParentContactOnlyWithoutOwnRoute(t *testing.T) {
	for _, mode := range []string{"vouched", "unproven", "own socket", "closed parent"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			srv, eng, _ := restartableQueueServer(t, dir)
			relay, detach := eng.AttachHumanRelay()
			defer detach()
			call := func(name string, args map[string]any) map[string]any {
				t.Helper()
				return sendNoteCall(t, srv, name, args)
			}
			parent := call("register", map[string]any{"name": "hosting", "nonce": "fixture-parent", "kind": "persistent"})
			lead := call("register", map[string]any{"name": "lead", "nonce": "fixture-lead", "kind": "persistent"})
			if parent["token"] == nil || lead["token"] == nil {
				t.Fatal("setup: could not register parent and coordinator")
			}
			if res, err := eng.GrantRole(t.Context(), "lead", core.RoleCoordinator); err != nil || res["error"] != nil {
				t.Fatalf("setup: grant coordinator: %v / %v", res, err)
			}
			args := map[string]any{"name": "worker", "kind": "persistent", "parent": "hosting"}
			if mode != "unproven" {
				const nonce = "fixture-one-use-vouch"
				if vouch := call("vouch_child", map[string]any{"token": parent["token"], "nonce": nonce}); vouch["ok"] != true {
					t.Fatalf("setup: vouch_child: %v", vouch)
				}
				args["parent_nonce"] = nonce
			}
			if mode == "own socket" {
				args["session_id"] = "84331408-9ee0-47ed-9062-c9a101e9d80e"
			}
			child := call("register", args)
			if child["token"] == nil || child["agent_id"] != "worker" {
				t.Fatalf("setup: register child failed: %v", child)
			}
			if a := readStopLedger(t, dir).Agents["worker"]; a.Parent != "hosting" || a.ParentProven != (mode != "unproven") {
				t.Fatalf("setup: unexpected lineage evidence: parent=%q proven=%v", a.Parent, a.ParentProven)
			}
			switch mode {
			case "own socket":
				defer eng.AttachSelfWaker("worker", args["session_id"].(string))()
			case "closed parent":
				if res := call("sign_off", map[string]any{"token": parent["token"]}); res["ok"] != true {
					t.Fatalf("setup: sign off parent failed: %v", res)
				}
			}
			aliasSweep(t, eng, "worker")
			wantParent := mode == "vouched"
			for _, view := range []map[string]any{
				aliasRow(t, eng, "worker"),
				call("diagnose_wake", map[string]any{"token": lead["token"], "agent": "worker"}),
			} {
				hint := fmt.Sprint(view["wake"])
				if strings.Contains(hint, "hosted by hosting") != wantParent {
					t.Errorf("incorrect parent recovery advice: %q", hint)
				}
			}
			events, unsubscribe := eng.Subscribe(0)
			defer unsubscribe()
			const body = "private child request"
			sent := call("send", map[string]any{
				"token": lead["token"], "to": "worker", "type": "request", "priority": "high", "body": body,
			})
			if sent["msg_serial"] == nil {
				t.Fatalf("setup: real send failed: %v", sent)
			}
			if mode == "own socket" {
				if hosts := readStopLedger(t, dir).Contacts; len(hosts) != 0 {
					t.Fatalf("the child's own route was bypassed: %v", hosts)
				}
				return
			}
			if wantParent {
				waitForHostedContact(t, events)
				box := call("check_in", map[string]any{"token": parent["token"]})
				updates := fmt.Sprint(box["agent_updates"])
				if !strings.Contains(updates, "waits for its parent to resume it") || strings.Contains(updates, body) {
					t.Errorf("incorrect metadata-only contact for the parent: %q", updates)
				}
				if pending, err := eng.PendingForHuman(t.Context()); err != nil || len(pending) != 0 {
					t.Errorf("parent contact also paged the human: %v / %v", pending, err)
				}
				select {
				case notice := <-relay:
					t.Errorf("parent contact reached the human relay: %+v", notice)
				default:
				}
				mail := call("inbox", map[string]any{"token": child["token"]})
				if !strings.Contains(fmt.Sprint(mail["messages"]), body) {
					t.Errorf("the request did not remain in the child's mailbox: %v", mail["messages"])
				}
				return
			}
			select {
			case notice := <-relay:
				if notice.Type != "contact" || notice.Contact == nil || notice.Contact.Recipient != "worker" {
					t.Fatalf("unreachable child sent an unexpected notice: %+v", notice)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no human contact for unhosted child")
			}
		})
	}
}
