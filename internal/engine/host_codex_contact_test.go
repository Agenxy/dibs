// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

func TestJoinedCodexAcceptedContactChecksDestinationTurn(t *testing.T) {
	for _, scenario := range []string{"busy", "quiet", "mail-read", "old-bridge"} {
		t.Run(scenario, func(t *testing.T) {
			verifyJoinedCodexAcceptedContact(t, scenario)
		})
	}
}

func verifyJoinedCodexAcceptedContact(t *testing.T, scenario string) {
	t.Helper()
	const host = "joined-contact-test"
	const thread = "a79f38c1-cb8c-4325-83fc-6c18720afac6"
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	e := New(core.NewState("hub", core.DefaultLimits()), &memLedger{}, deadProber{})
	e.SetHostID("hub")
	e.SetHumanNotifier(noContactDesktop{})
	go e.Run(ctx)
	t.Cleanup(func() { cancel(); <-e.Done() })
	stopWakeTimersOnCleanup(t, e)
	cred, err := e.HostCredentialByHuman(ctx, "add", host, "Joined contact fixture")
	if err != nil {
		t.Fatal(err)
	}
	joined, closeAuth, err := e.AuthenticateHost(ctx, cred["credential"].(string))
	if err != nil {
		t.Fatal(err)
	}
	defer closeAuth()
	do := func(ctx context.Context, op core.Op) core.Result {
		t.Helper()
		r, err := e.Do(ctx, &op)
		if err != nil || r["error"] != nil {
			t.Fatalf("fixture operation %s: %v / %v", op.Kind, r, err)
		}
		return r
	}
	worker := do(joined, core.Op{
		Kind: core.OpRegister, Name: "worker", SessionID: thread,
		Agent: &core.AgentInfo{HostID: host, Harness: "Codex", Surface: harnessenv.ChatGPTApp},
	})["token"].(string)
	sender := do(ctx, core.Op{Kind: core.OpRegister, Name: "sender"})["token"].(string)
	requests, detach, err := e.AttachHostBridgeCapabilities(host, []string{"codex"}, nil, 0,
		true, true, true, false, false, true, false, false, scenario != "old-bridge")
	if err != nil {
		t.Fatal(err)
	}
	defer detach()
	receive := func(stage string) WakeRequest {
		t.Helper()
		select {
		case r := <-requests:
			return r
		case <-ctx.Done():
			t.Fatalf("%s: no request reached the enrolled host", stage)
			return WakeRequest{}
		}
	}
	id := do(ctx, core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker",
		MsgType: core.MsgRequest, Body: "joined contact marker",
	})["msg_serial"].(uint64)
	wr := receive("native wake")
	if wr.Thread != thread || wr.ReadOnly() ||
		!e.ReportJoinedHostWakeResult(joined, WakeResult{ID: wr.ID, Host: host, OK: true, NativeDelivery: "steered"}) {
		t.Fatalf("setup: failed native acceptance: %+v", wr)
	}
	for {
		r, err := e.query(ctx, func() core.Result {
			return core.Result{"accepted": !e.acceptedContacts["worker"].items[id].IsZero()}
		})
		if err != nil {
			t.Fatal("setup: did not record the native acceptance")
		}
		if r["accepted"] == true {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("setup: did not record the native acceptance")
		case <-time.After(10 * time.Millisecond):
		}
	}
	now := time.Now()
	r, err := e.query(ctx, func() core.Result {
		contact, ok := e.acceptedContacts["worker"]
		if !ok || contact.items[id].IsZero() {
			return core.Result{"setup": false}
		}
		contact.items[id] = now.Add(-acceptedContactAfter)
		e.sweep(now)
		return core.Result{"setup": true, "alerts": len(e.state.Contacts)}
	})
	if err != nil || r["setup"] != true {
		t.Fatalf("setup: native acceptance did not track original mail: %v / %v", r, err)
	}
	if scenario == "old-bridge" {
		if r["alerts"] != 1 {
			t.Fatalf("an old bridge should keep the unconfirmed contact: %v", r)
		}
		return
	}
	if r["alerts"] != 0 {
		t.Fatalf("scheduled contact escalated before asking the destination host: %v", r)
	}
	probe := receive("read-only contact check")
	for !probe.ReadOnly() {
		if !e.ReportJoinedHostWakeResult(joined, WakeResult{ID: probe.ID, Host: host, OK: true, NativeDelivery: "settled"}) {
			t.Fatalf("setup: could not settle concurrent wake: %+v", probe)
		}
		probe = receive("read-only contact check")
	}
	if !probe.ReadOnly() || probe.Thread != thread || probe.CodexCheck == nil || probe.CodexCheck.Nonce == "" {
		t.Fatalf("wrong observation route: %+v", probe)
	}
	if scenario == "mail-read" {
		if _, err := e.ReadMail(WithHostAgentToken(joined, worker), worker, id, false); err != nil {
			t.Fatal(err)
		}
	}
	active := time.Time{}
	if scenario == "busy" {
		active = now.Add(-6 * time.Hour)
	}
	raw, err := json.Marshal(map[string]any{"id": probe.ID, "host": host, "codex_observation": map[string]any{
		"nonce":   probe.CodexCheck.Nonce,
		"contact": map[string]any{"started_at": active, "observed_at": time.Now()},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var report WakeResult
	if err := json.Unmarshal(raw, &report); err != nil || !e.ReportJoinedHostWakeResult(joined, report) {
		t.Fatalf("host contact observation refused: %v", err)
	}
	for {
		r, err := e.query(ctx, func() core.Result {
			busy := false
			for _, n := range e.notices["sender"] {
				busy = busy || strings.Contains(n.Text, "queued behind a running turn")
			}
			e.wakeWorkers.mu.Lock()
			checking := false
			for _, job := range e.wakeWorkers.active {
				checking = checking || job.Attempt == "joined-codex-contact"
			}
			e.wakeWorkers.mu.Unlock()
			return core.Result{"alerts": len(e.state.Contacts), "busy": busy, "checking": checking}
		})
		if err != nil {
			t.Fatalf("contact observation did not settle: %v", err)
		}
		if scenario == "quiet" && r["alerts"] == 1 || scenario == "busy" && r["alerts"] == 0 && r["busy"] == true {
			break
		}
		if scenario == "mail-read" && r["checking"] == false {
			if r["alerts"] != 0 {
				t.Fatalf("read mail produced a delayed contact alert: %v", r)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("wrong outcome for %s: %v", scenario, r)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
