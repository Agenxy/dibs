// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/codexipc"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/testexec"
)

// Settled describes the IPC-return handshake, never ownership of every thread.
// A real held send must reach the ordinary queue/wake route afterward, without
// any speculative pre-admission open. No test sets appSettled itself.
func TestAppReturnHandshakeAllowsLaterUnownedMailToWake(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DIBS_DIR", dir)
	app := testcodexipc.Start(t, "idle", nil)
	app.Owns = func(string) bool { return false }
	binary := filepath.Join(t.TempDir(), "codex")
	if b, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("build fixture %v: %s", err, b)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	var epoch atomic.Value
	epoch.Store("app:A")
	var samples atomic.Int32
	previousEpoch, previousOwned, previousShower := appRestartEpoch.Load(), appThreadOwned, shower
	appRestartEpoch.Store(func() (string, bool) { samples.Add(1); return epoch.Load().(string), true })
	appThreadOwned = codexipc.Owned
	opened := make(chan struct{}, 1)
	var passOpens atomic.Int32
	var ordinaryOpens atomic.Int32
	shower = &harnessenv.Shower{
		Ownership: func(string) harnessenv.ThreadOwnership {
			return harnessenv.ThreadOwnership{Running: true, Known: true, Loaded: false, Epoch: "app:B"}
		},
		Open: func([]string) error {
			if _, err := os.Stat(filepath.Join(os.Getenv("CODEX_HOME"), "pending.json")); err != nil {
				if !os.IsNotExist(err) {
					return err
				}
				passOpens.Add(1)
				return errors.New("fixture: restart navigation refused")
			}
			ordinaryOpens.Add(1)
			select {
			case opened <- struct{}{}:
			default:
			}
			return nil
		},
	}
	t.Cleanup(func() {
		appRestartEpoch.Store(previousEpoch)
		appThreadOwned, shower = previousOwned, previousShower
	})
	e, ctx, _, sender := nativeAppEngine(t)
	e.SetWakeCommands(map[string]WakeCommand{"codex": {Argv: []string{binary, "queue", "--thread", "{thread}", "--message", "{message}"}}})
	for deadline := time.Now().Add(9 * time.Second); samples.Load() < 3; {
		if time.Now().After(deadline) {
			t.Fatal("setup: epoch watcher never sampled the app")
		}
		<-time.After(20 * time.Millisecond)
	}
	if settled, _ := e.appSettled.Load().(string); settled != "app:A" {
		t.Fatalf("setup: watcher baseline=%q", settled)
	}
	// Store real held mail before exposing the new epoch. The writer keeps
	// the send's wake worker and the epoch watcher behind the same setup turn.
	var returnedAt time.Time
	result, err := e.query(ctx, func() core.Result {
		r, err := e.exec(&core.Op{
			Kind: core.OpSendMessage, Token: sender, To: "worker",
			MsgType: core.MsgQuestion, Body: "held during partial restart",
		}, time.Now())
		if err != nil {
			return core.Result{"error": err}
		}
		returnedAt = time.Now()
		epoch.Store("app:B")
		return r
	})
	if err != nil || result["msg_serial"] == nil {
		t.Fatalf("setup: held restart mail was not stored: %v %v", result, err)
	}
	// Let the watcher run the one real pass. Calling afterAppReturn here as
	// well races the watcher's pass and can hold the ordinary-mail opener.
	for deadline := time.Now().Add(9 * time.Second); ; {
		settled, _ := e.appSettled.Load().(string)
		if settled == "app:B" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("setup: watcher pass did not refuse and settle: attempts=%d settled=%q", passOpens.Load(), settled)
		}
		<-time.After(20 * time.Millisecond)
	}
	if passOpens.Load() != 0 {
		t.Fatalf("return attempted an open before queue admission: %d", passOpens.Load())
	}
	boundary, err := os.ReadFile(filepath.Join(dir, "queued-wakes", "app-restart.json"))
	if err != nil {
		t.Fatalf("observed app return lost the previous incarnation's queue boundary: %v", err)
	}
	var restart struct {
		PreviousSeen time.Time `json:"queued_at"`
	}
	if json.Unmarshal(boundary, &restart) != nil || restart.PreviousSeen.IsZero() ||
		!restart.PreviousSeen.Before(returnedAt) {
		t.Fatalf("queue recovery boundary does not date the older app: %s", boundary)
	}
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Fatalf("later unloaded mail did not reach its ordinary open route; appReturnPending=%t", e.appReturnPending())
	}
	waitWakeDone(t, e, "worker")
	if ordinaryOpens.Load() != 1 {
		t.Fatalf("ordinary delivery requested %d wakes, want one", ordinaryOpens.Load())
	}
	if e.appReturnPending() {
		t.Fatal("finished partial pass still holds later mail")
	}
	if len(app.Inputs()) != 0 {
		t.Fatal("unowned fixture unexpectedly accepted native input")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("CODEX_HOME"), "pending.json")); err != nil {
		t.Fatal("ordinary route did not admit the queued notice:", err)
	}
}
