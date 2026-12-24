// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestNudgeOldNativeCallbackCannotOverwriteNewRouteReceipt(t *testing.T) {
	var blocked atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	var once, unblock sync.Once
	ipc := testcodexipc.Start(t, "idle", func() {
		if blocked.Load() {
			once.Do(func() { close(entered) })
			<-release
		}
	})
	e, ctx, worker, sender := nativeAppEngine(t)
	e.SetHumanNotifier(noContactDesktop{})
	t.Cleanup(func() { unblock.Do(func() { close(release) }) })
	f := usageCheckFixtureFrom(t, &acceptedContactFixture{e, ctx, ipc, worker, sender})
	id := transitionPendingMail(t, f)
	waitUsageReceipt(t, f, id, "held")
	blocked.Store(true)
	first, err := e.Nudge(ctx, sender, "worker")
	if err != nil || first["nudge_id"] == nil {
		t.Fatalf("setup: first explicit nudge: %v %v", first, err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("setup: native adapter never reached the pre-input barrier")
	}
	var old *usageNudge
	if _, err := e.query(ctx, func() core.Result {
		old = e.currentUsageNudge(e.state.Agents["worker"])
		return nil
	}); err != nil || old == nil || !old.started {
		t.Fatal("setup: no started old plan:", err)
	}
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{
		filepath.Join(t.TempDir(), "new-codex"), "queue", "--thread", "{thread}", "--message", "{message}",
	}}})
	second, err := e.Nudge(ctx, sender, "worker")
	if err != nil || second["nudge_id"] == nil || second["nudge_id"] == first["nudge_id"] {
		t.Fatalf("new route reused the old receipt: %v %v", second, err)
	}
	blocked.Store(false)
	unblock.Do(func() { close(release) })
	current := waitNudgeResult(t, f)
	// The already-admitted native plan owns this mail. The new route's
	// independent attempt may submit nothing, but cannot borrow its acceptance.
	if current["nudge_id"] != second["nudge_id"] || current["status"] != "not_attempted" ||
		current["accepted"] != false || len(ipc.Inputs()) != 2 {
		t.Fatalf("old callback clobbered or duplicated the new route: %v inputs=%d", current, len(ipc.Inputs()))
	}
	v, err := e.query(ctx, func() core.Result {
		return core.Result{"settled": old.settled, "status": old.view["status"], "accepted": old.view["accepted"]}
	})
	if err != nil || v["settled"] != true || v["status"] != "attempted" || v["accepted"] != true {
		t.Fatalf("old plan lost its own honest completion: %v %v", v, err)
	}
}
