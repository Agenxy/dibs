// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func setupJoinedWakeRestart(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake desktop native IPC uses a Unix socket")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
	t.Setenv("DIBS_NOTIFY", "off")
}

func TestWake835ActualJoinRestart(t *testing.T) {
	setupJoinedWakeRestart(t)
	f := hostHumanRecoveryDaemon(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	const host = "matrix-restarting-host"
	client := wake835Joined(f, f.admin(t, "add", host))
	app := testcodexipc.Start(t, "idle", nil)
	worker := wake835Register(t, f, client, "restart-codex", "Codex", harnessenv.ChatGPTApp, testcodexipc.Thread, nil)
	sender := f.tool(t, "register", map[string]any{"name": "restart-hub-source", "nonce": "restart-sender-fixture"})["token"]
	f.tool(t, "check_in", map[string]any{"token": sender})
	b := wake835HostBridge(t, f, client, host, map[string]boardconfig.WakeExec{
		"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
	})
	stop := wake835Start(t, ctx, b, client)
	serial := wake835Mail(t, f, sender, worker["agent_id"], "835 restart pre-reboot private body")
	first := wake835Report(t, ctx, client, func(r wake835Receipt) bool { return r.result.NativeDelivery != "" && r.result.CodexObservation == nil })
	if !first.result.OK || first.result.NativeDelivery != "accepted" || first.status != 200 || len(app.Inputs()) != 1 {
		t.Fatalf("pre-restart positive control for serial %v did not deliver once: %+v", serial, first)
	}
	pending := f.tool(t, "read_mail", map[string]any{"token": sender, "msg_serial": serial})["message"].(map[string]any)
	if pending["state"] != "pending" || pending["consumed"] != false {
		t.Fatalf("setup: only wake receipt should be present, got %v", pending)
	}
	key := fmt.Sprintf("mail:%s\x00%.0f", worker["agent_id"], serial)
	waitJoinedRestartCache(t, ctx, f, func(cache joinedRestartCache) bool { return len(cache.Items[key]) != 0 })
	t.Logf("confirmed durable wake receipt for serial %v", serial)

	stop()
	wake835WaitDisconnected(t, ctx, f, client)
	wake835Start(t, ctx, b, client)
	expectQuietJoinedWake(t, ctx, client, app, 1, "reattach to same hub")

	oldPID, newPID := f.restart(t)
	if oldPID == newPID {
		t.Fatal("scratch daemon did not restart")
	}
	waitRelayFixture(t, ctx, client.attach, "same host bridge attached to restarted production listener")
	expectQuietJoinedWake(t, ctx, client, app, 1, fmt.Sprintf("restart %d -> %d with delivered serial %v", oldPID, newPID, serial))
	// Complete the old question via the worker to prevent it from running
	// alongside the second deliberately fresh input.
	wake835Call(t, f, client, "respond", map[string]any{"token": worker["token"], "msg_serial": serial, "disposition": "answer", "body": "fixture confirmation"}, nil)
	fresh := wake835Mail(t, f, sender, worker["agent_id"], "835 restart fresh control body")
	second := wake835Report(t, ctx, client, func(r wake835Receipt) bool { return r.result.NativeDelivery != "" && r.result.CodexObservation == nil })
	if !second.result.OK || second.result.NativeDelivery != "accepted" || second.status != 200 || len(app.Inputs()) != 2 {
		t.Fatalf("fresh serial %v did not reach retained bridge: %+v", fresh, second)
	}
	t.Logf("PASS reboot %d -> %d with same host bridge; delivered unread %v never repeated, fresh %v accepted once", oldPID, newPID, serial, fresh)
}

type joinedRestartCache struct {
	Items      map[string]json.RawMessage `json:"items"`
	HostEpochs map[string]string          `json:"joined_codex_epoch"`
}

func waitJoinedRestartCache(t *testing.T, ctx context.Context, f hostHumanDaemonFixture, ready func(joinedRestartCache) bool) {
	t.Helper()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		raw, err := os.ReadFile(filepath.Join(f.dataDir, "wake-receipts.json"))
		var cache joinedRestartCache
		if err == nil && json.Unmarshal(raw, &cache) == nil && ready(cache) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("expected wake receipt or process observation was not persisted")
		case <-tick.C:
		}
	}
}

func expectQuietJoinedWake(
	t *testing.T, ctx context.Context, client wake835Client, app *testcodexipc.Server, inputs int, stage string,
) {
	t.Helper()
	quiet := time.NewTimer(1250 * time.Millisecond)
	defer quiet.Stop()
	for {
		select {
		case r := <-client.receipts:
			if r.result.NativeDelivery != "" {
				t.Fatalf("%s sent an extra wake: %d fake inputs, HTTP=%d receipt=%d disposition=%s",
					stage, len(app.Inputs()), r.status, r.result.ID, r.result.NativeDelivery)
			}
		case <-quiet.C:
			if count := len(app.Inputs()); count != inputs {
				t.Fatalf("%s: got %d fake inputs, wanted %d", stage, count, inputs)
			}
			return
		case <-ctx.Done():
			t.Fatalf("%s: did not finish the quiet window", stage)
		}
	}
}

func TestWake835ActualJoinedCodexAppRestart(t *testing.T) {
	setupJoinedWakeRestart(t)
	f := hostHumanRecoveryDaemon(t)
	ctx, cancel := context.WithTimeout(t.Context(), 48*time.Second)
	defer cancel()
	const host = "matrix-app-restart-host"
	client := wake835Joined(f, f.admin(t, "add", host))
	app := testcodexipc.Start(t, "idle", nil)
	worker := wake835Register(t, f, client, "app-restart-codex", "Codex", harnessenv.ChatGPTApp, testcodexipc.Thread, nil)
	freshThread := "01a0696b-8446-7821-a992-9dc7f6a43a29"
	freshWorker := wake835Register(t, f, client, "new-app-codex", "Codex", harnessenv.ChatGPTApp, freshThread, nil)
	sender := f.tool(t, "register", map[string]any{"name": "app-restart-sender", "nonce": "app-restart-sender-fixture"})["token"]
	f.tool(t, "check_in", map[string]any{"token": sender})
	b := wake835HostBridge(t, f, client, host, map[string]boardconfig.WakeExec{
		"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
	})
	firstEpoch, secondEpoch := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var appEpoch atomic.Value
	appEpoch.Store("absent")
	b.observeCodexEpoch = func() (string, bool) { return appEpoch.Load().(string), true }
	wake835Start(t, ctx, b, client)
	wake835Report(t, ctx, client, func(r wake835Receipt) bool {
		return r.status == 200 && r.result.CodexObservation != nil && r.result.CodexObservation.AppEpoch == "absent"
	})
	appEpoch.Store(firstEpoch)
	serial := wake835Mail(t, f, sender, worker["agent_id"], "unread when Codex restarts")
	first := wake835Report(t, ctx, client, func(r wake835Receipt) bool { return r.result.NativeDelivery == "accepted" })
	if !first.result.OK || first.status != 200 || len(app.Inputs()) != 1 {
		t.Fatalf("setup: first app did not accept exactly one wake: %+v", first)
	}
	key := fmt.Sprintf("mail:%s\x00%.0f", worker["agent_id"], serial)
	waitJoinedRestartCache(t, ctx, f, func(cache joinedRestartCache) bool {
		return cache.HostEpochs[host] == firstEpoch && len(cache.Items[key]) != 0
	})

	f.restart(t)
	waitRelayFixture(t, ctx, client.attach, "joined bridge reattached after hub restart")
	expectQuietJoinedWake(t, ctx, client, app, 1, "unchanged app after hub restart")

	replacement := testcodexipc.Start(t, "idle", nil)
	appEpoch.Store(secondEpoch)
	fresh := wake835Mail(t, f, sender, freshWorker["agent_id"], "mail sent to the new app before its epoch poll")
	accepted := func(r wake835Receipt) bool { return r.result.NativeDelivery == "accepted" }
	current := wake835Report(t, ctx, client, accepted)
	if !current.result.OK || current.status != 200 || current.result.CodexAppEpoch != secondEpoch ||
		len(replacement.Inputs()) != 1 {
		t.Fatalf("new serial %v did not get accepted by the replacement app: %+v", fresh, current)
	}
	freshKey := fmt.Sprintf("mail:%s\x00%.0f", freshWorker["agent_id"], fresh)
	waitJoinedRestartCache(t, ctx, f, func(cache joinedRestartCache) bool {
		return cache.HostEpochs[host] == firstEpoch && len(cache.Items[freshKey]) != 0
	})

	second := wake835Report(t, ctx, client, accepted)
	if !second.result.OK || second.status != 200 || second.result.CodexAppEpoch != secondEpoch ||
		len(replacement.Inputs()) != 2 || len(app.Inputs()) != 1 {
		t.Fatalf("replacement process did not recover serial %v exactly once: %+v", serial, second)
	}
	for i, want := range []string{freshThread, testcodexipc.Thread} {
		params := replacement.Inputs()[i]["params"].(map[string]any)
		if params["conversationId"] != want {
			t.Fatalf("replacement app input %d landed in %v, want %s", i, params["conversationId"], want)
		}
	}
	select {
	case <-client.attach:
		t.Fatal("app restart recovery reattached the host stream")
	default:
	}
	expectQuietJoinedWake(t, ctx, client, replacement, 2, "replacement app")
}

func TestWake835ActualJoinRestartRecoversUnconfirmed(t *testing.T) {
	for _, state := range []string{"unreported", "refused"} {
		t.Run(state, func(t *testing.T) {
			setupJoinedWakeRestart(t)
			f := hostHumanRecoveryDaemon(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			const host = "matrix-unconfirmed-host"
			var drop atomic.Bool
			drop.Store(state == "unreported")
			client := wake835Joined(f, f.admin(t, "add", host), func(r engine.WakeResult) bool {
				return r.NativeDelivery == "accepted" && drop.CompareAndSwap(true, false)
			})
			mode := "idle"
			if state == "refused" {
				mode = "refused"
			}
			firstApp := testcodexipc.Start(t, mode, nil)
			worker := wake835Register(t, f, client, "unconfirmed-codex", "Codex", harnessenv.ChatGPTApp, testcodexipc.Thread, nil)
			sender := f.tool(t, "register", map[string]any{"name": "unconfirmed-sender", "nonce": "unconfirmed-sender-fixture"})["token"]
			f.tool(t, "check_in", map[string]any{"token": sender})
			b := wake835HostBridge(t, f, client, host, map[string]boardconfig.WakeExec{
				"codex": {Argv: []string{"codex", "queue", "--thread", "{thread}", "--message", "{message}"}},
			})
			wake835Start(t, ctx, b, client)
			serial := wake835Mail(t, f, sender, worker["agent_id"], "receipt lost or refused before hub restart")
			delivery := func(r wake835Receipt) bool { return r.result.CodexObservation == nil && r.result.ID != 0 }
			report := wake835Report(t, ctx, client, delivery)
			if state == "unreported" && (report.status != 0 || !report.result.OK) {
				t.Fatalf("setup: wanted a dropped acceptance, got %+v", report)
			}
			if state == "refused" && (report.status != 200 || report.result.OK) {
				t.Fatalf("setup: wanted an authenticated failed receipt, got %+v", report)
			}
			if len(firstApp.Inputs()) != 1 {
				t.Fatal("setup: first app did not receive one attempt")
			}
			recovered := testcodexipc.Start(t, "idle", nil)
			f.restart(t)
			waitRelayFixture(t, ctx, client.attach, "bridge reattached after unconfirmed wake")
			report = wake835Report(t, ctx, client, delivery)
			if report.status != 200 || !report.result.OK || report.result.NativeDelivery != "accepted" {
				t.Fatalf("serial %v did not receive a confirmed wake after restart: %+v", serial, report)
			}
			expectQuietJoinedWake(t, ctx, client, recovered, 1, state+" delivery recovery")
		})
	}
}
