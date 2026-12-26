// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testexec"
)

// A real no-owner response, queue admission, cold-open callback and sweep
// exercise the other production alert path. Only external app edges are fake.
func TestOpenToolQueueSweepKeepsMailBehindRunningTurn(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	if out, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("setup queue fixture: %v: %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	for _, scenario := range []string{"running", "sleep-tokenusage"} {
		t.Run(scenario, func(t *testing.T) { verifyOpenToolQueueSweep(t, binary, scenario) })
	}
}

func verifyOpenToolQueueSweep(t *testing.T, binary, scenario string) {
	t.Helper()
	// App-open attempt memos are board-scoped, not CODEX_HOME-scoped. Each
	// scenario must enter the real opener rather than inherit the prior memo.
	t.Setenv("DIBS_DIR", t.TempDir())
	now := time.Now().UTC()
	started, called := now.Add(-23*time.Hour), now.Add(-6*time.Hour)
	if scenario == "sleep-tokenusage" {
		started, called = now.Add(-48*time.Hour), now.Add(-3*time.Minute)
	}
	priorProbe := wakeAppLifetimeProbe.Load()
	wakeAppLifetimeProbe.Store(func() harnessenv.WakeAppLifetime {
		return harnessenv.WakeAppLifetime{Known: true, StartedAt: started.Add(-time.Hour), ObservedAt: time.Now()}
	})
	t.Cleanup(func() { wakeAppLifetimeProbe.Store(priorProbe) })
	f := newAcceptedContactFixture(t)
	f.ipc.Owns = func(string) bool { return false }
	f.e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		binary, "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	priorShower := shower
	opened := false
	shower = &harnessenv.Shower{Holds: func(string) bool { return false }, Open: func([]string) error {
		opened = true
		return errors.New("fixture: app-open observation unavailable")
	}}
	t.Cleanup(func() { waitWakeDone(t, f.e, "worker"); shower = priorShower })
	writeOpenToolContactRollout(t, started, called, scenario)
	sent, err := f.e.Do(f.ctx, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "fixture queued request",
	})
	if err != nil || sent["msg_serial"] == nil {
		t.Fatalf("setup send: %v / %v", sent, err)
	}
	id := sent["msg_serial"].(uint64)
	waitWakeDone(t, f.e, "worker")
	awaitQueuedContactProbe(t, f.e)
	if !opened || len(f.ipc.Inputs()) != 0 {
		t.Fatal("setup: actual no-owner/cold-queue route was not entered")
	}
	setup, err := f.e.query(f.ctx, func() core.Result {
		pending, ok := f.e.queuedOpenContacts["worker"]
		if !ok || !pending.plan.canObserveQueuedContact() {
			return core.Result{"error": "setup: no observable retained queue contact"}
		}
		pending.due = time.Now().Add(-time.Second)
		f.e.queuedOpenContacts["worker"] = pending
		f.e.sweep(time.Now())
		return nil
	})
	if err != nil || setup["error"] != nil {
		t.Fatalf("queued-contact setup failed: %v / %v", setup, err)
	}
	awaitQueuedContactProbe(t, f.e)
	state, err := f.e.query(f.ctx, func() core.Result {
		pending := f.e.queuedOpenContacts["worker"]
		m := f.e.state.Messages[id]
		return core.Result{"contacts": len(f.e.state.Contacts), "busy": pending.busySince, "pending": m.State == core.MsgStatePending && !m.Consumed}
	})
	if err != nil || state["contacts"] != 0 || state["pending"] != true || state["busy"] != started {
		t.Fatalf("actual queued-contact sweep lost the long-running call: %v / %v", state, err)
	}
	view, err := f.e.Inbox(f.ctx, f.sender)
	if err != nil || !strings.Contains(fmt.Sprint(view["agent_updates"]), "queued behind a running turn since "+started.Format(time.RFC3339Nano)) {
		t.Fatalf("sender did not receive the running-turn queue receipt: %v / %v", view, err)
	}
}
