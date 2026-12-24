// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

// New public previews deliberately mint v4. Preserve the historical v3 guard
// by supplying a real v3 typed request to the writer instead of changing its
// asserted prefix, reader feature or rollback verdict. No marker is injected:
// Engine.Do must still record the requirement before accepting the old format.
func recordedV3RecoveryRequest(f *supportedMergeFixture, direction string) uint64 {
	f.t.Helper()
	f.stop()
	box, err := ledger.LoadOrCreateKey(filepath.Join(f.dir, "key"))
	if err != nil {
		f.t.Fatal(err)
	}
	l, err := ledger.OpenReadOnly(filepath.Join(f.dir, "ledger.jsonl"), "merge-fixture", box)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = l.Close() })
	state := core.NewState("merge-fixture", core.DefaultLimits())
	if _, err := l.Replay(state); err != nil {
		f.t.Fatal("setup: replay before legacy v3 request", err)
	}
	from, into, lead := f.source["agent_id"].(string), f.into["agent_id"].(string), f.lead["agent_id"].(string)
	r := &core.RecoveryRequest{
		From: from, Into: into, SourceCreated: state.Agents[from].CreatedSerial,
		SurvivorCreated: state.Agents[into].CreatedSerial, CoordinatorCreated: state.Agents[lead].CreatedSerial,
		Fence: "v3:sha256:" + strings.Repeat("a", 64),
	}
	proposer, recipient, token := into, lead, f.into["token"].(string)
	if direction == "coordinator" {
		proposer, recipient, token = lead, into, f.lead["token"].(string)
	}
	r.Fence = state.RecoveryFence(r, proposer, 0)
	if !strings.HasPrefix(r.Fence, "v3:sha256:") {
		f.t.Fatal("setup: recorded prefix did not select the frozen v3 projection")
	}
	if err := l.Close(); err != nil {
		f.t.Fatal(err)
	}
	f.srv, f.e, f.stop = supportedMergeServer(f.t, f.dir)
	result, err := f.e.Do(f.t.Context(), &core.Op{
		Kind: core.OpSendMessage, Token: token, To: recipient, MsgType: core.MsgRequest,
		Body: "historical v3 consent", Recovery: r,
	})
	if err != nil {
		f.t.Fatal("legacy typed v3 request rejected before its reader control", err)
	}
	serial, ok := result["msg_serial"].(uint64)
	if !ok || serial == 0 {
		f.t.Fatal("setup: legacy request did not commit a serial")
	}
	return serial
}
