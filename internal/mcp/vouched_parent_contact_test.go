// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package mcp

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestVouchedChildUsesParentContactOnlyWithoutOwnRoute(t *testing.T) {
	for _, mode := range []string{"vouched", "live nonce", "dormant nonce", "session reattach", "unproven", "own socket", "closed parent"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			srv, eng, _ := restartableQueueServer(t, dir)
			relay, detach, relayAttachErr := eng.AttachHumanRelay()
			if relayAttachErr != nil {
				t.Fatal(relayAttachErr)
			}
			defer detach()
			call := func(name string, args map[string]any) map[string]any {
				t.Helper()
				return sendNoteCall(t, srv, name, args)
			}
			args := map[string]any{"name": "worker", "kind": "persistent"}
			recoveryResult := ""
			switch mode {
			case "live nonce", "dormant nonce":
				args["nonce"] = "fixture-worker"
				recoveryResult = "resumed"
				if mode == "dormant nonce" {
					recoveryResult = "reattached"
				}
			case "unproven", "closed parent":
				// These controls are independently known to have a harness.
				args["harness"] = "fixture-terminal"
			case "session reattach":
				delete(args, "kind")
				args["session_id"] = "fixture-session"
				recoveryResult = "reattached"
			}
			if recoveryResult != "" {
				if child := call("register", args); child["token"] == nil || child["agent_id"] != "worker" {
					t.Fatalf("setup: initial child registration failed: %v", child)
				}
			}
			parent := call("register", map[string]any{"name": "hosting", "nonce": "fixture-parent", "kind": "persistent"})
			lead := call("register", map[string]any{"name": "lead", "nonce": "fixture-lead", "kind": "persistent"})
			if parent["token"] == nil || lead["token"] == nil {
				t.Fatal("setup: could not register parent and coordinator")
			}
			if res, err := eng.GrantRole(t.Context(), "lead", core.RoleCoordinator); err != nil || res["error"] != nil {
				t.Fatalf("setup: grant coordinator: %v / %v", res, err)
			}
			if mode == "dormant nonce" || mode == "session reattach" {
				aliasSweep(t, eng, "worker")
			}
			args["parent"] = "hosting"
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
			if recoveryResult != "" && child[recoveryResult] != true {
				t.Fatalf("existing registration did not return %s: %v", recoveryResult, child)
			}
			st := readStopLedger(t, dir)
			if fenced := slices.Contains(st.RequiredFeatures, core.FeatureReattachParentVouch); fenced != (recoveryResult != "") {
				t.Errorf("the durable reader requirement should match the reattachment effect, got %v", fenced)
			}
			if args["parent_nonce"] != nil && len(st.Agents["hosting"].ChildNonces) != 0 {
				t.Error("the parent's voucher is still outstanding after registration")
			}
			if a := st.Agents["worker"]; a.Parent != "hosting" || a.ParentProven != (mode != "unproven") {
				t.Errorf("unexpected lineage evidence: parent=%q proven=%v", a.Parent, a.ParentProven)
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
			wantParent := mode == "vouched" || recoveryResult != ""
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

func TestRegisterRefusesAnUnavailableVouchOrChangeOfProvenParent(t *testing.T) {
	dir := t.TempDir()
	srv, _, _ := restartableQueueServer(t, dir)
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		return sendNoteCall(t, srv, name, args)
	}
	worker := map[string]any{"name": "worker", "nonce": "worker-fixture-nonce"}
	original := call("register", worker)
	parent := call("register", map[string]any{"name": "hosting", "nonce": "hosting-fixture-nonce"})
	other := call("register", map[string]any{"name": "other"})
	vouch := func(parent map[string]any, nonce string) {
		t.Helper()
		if r := call("vouch_child", map[string]any{"token": parent["token"], "nonce": nonce}); r["ok"] != true {
			t.Fatalf("setup: vouch_child: %v", r)
		}
	}
	refused := func(code string) {
		t.Helper()
		before := readStopLedger(t, dir)
		r := toolCall(t, srv, "register", worker)
		if r["code"] != code || r["hint"] == nil {
			t.Fatalf("expected %s with corrective hint, got %v", code, r)
		}
		after := readStopLedger(t, dir)
		if after.Serial != before.Serial {
			t.Fatalf("refused registration advanced the ledger from %d to %d", before.Serial, after.Serial)
		}
	}

	worker["parent"], worker["parent_nonce"] = "missing", "invalid-vouch"
	refused("E_BAD_PARENT_VOUCH")
	worker["parent"] = "hosting"
	refused("E_BAD_PARENT_VOUCH")
	const good = "fixture-good-voucher"
	vouch(parent, good)
	worker["parent_nonce"] = good
	if got := call("register", worker); got["token"] != original["token"] || got["agent_id"] != "worker" {
		t.Fatalf("lineage-only registration must preserve the active seat and token: %v", got)
	}
	refused("E_BAD_PARENT_VOUCH")

	const competing = "fixture-competing-voucher"
	vouch(other, competing)
	worker["parent"], worker["parent_nonce"] = "other", competing
	refused("E_PARENT_ALREADY_PROVEN")

	vouch(other, "fixture-closed-voucher")
	if r := call("sign_off", map[string]any{"token": other["token"]}); r["ok"] != true {
		t.Fatalf("setup: sign off: %v", r)
	}
	call("register", map[string]any{"name": "unproven", "nonce": "unproven-fixture-nonce"})
	worker["name"], worker["nonce"], worker["parent_nonce"] = "unproven", "unproven-fixture-nonce", "fixture-closed-voucher"
	refused("E_BAD_PARENT_VOUCH")

	vouch(original, "fixture-cycle-voucher")
	worker["name"], worker["nonce"] = "hosting", "hosting-fixture-nonce"
	worker["parent"], worker["parent_nonce"] = "worker", "fixture-cycle-voucher"
	refused("E_PARENT_CYCLE")
}
