// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/testexec"
)

func informationalQueueFixture(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "codex")
	if out, err := exec.Command("go", "build", "-o", binary, "../wakeexec/testdata/codexqueue").CombinedOutput(); err != nil {
		t.Fatalf("build queue fixture: %v %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	return binary
}

func awaitInformationalContact(ctx context.Context, eng *engine.Engine) (core.Result, error) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	var last core.Result
	for {
		board, err := eng.Board(ctx)
		if err != nil {
			return last, err
		}
		last = board
		if strings.Contains(fmt.Sprint(board["contact_alerts"]), "worker") {
			return board, nil
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-tick.C:
		}
	}
}

func informationalContactFailure(board core.Result, trace *engine.RequestStageTrace, err error) string {
	stacks := make([]byte, 1<<20)
	n := runtime.Stack(stacks, true)
	return fmt.Sprintf("setup: app failure did not produce a contact: %v; %s; last board=%v\n%s", err, trace, board, stacks[:n])
}

type heldContactLedger struct {
	engine.Ledger
	hold func()
}

func (l heldContactLedger) Append(serial uint64, at time.Time, op *core.Op) error {
	switch op.Kind {
	case core.OpContactEscalate, core.OpContactDiagnosed, core.OpContactJoin:
		l.hold()
	}
	return l.Ledger.Append(serial, at, op)
}

// Every control enters through real MCP send, native IPC, queue command and
// app-open paths. The fixture holds an actual I/O edge; it never writes the
// expected stage into the trace. A blocked ledger also proves Board's query
// cannot outlive the observation deadline while the writer is unavailable.
func TestInformationalContactTimeoutNamesHeldProductionStage(t *testing.T) {
	binary := informationalQueueFixture(t)
	for _, mode := range []string{"native", "queue", "open", "ledger"} {
		t.Run(mode, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			var enterOnce, releaseOnce sync.Once
			hold := func() { enterOnce.Do(func() { close(entered) }); <-release }
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			// Register before any failing setup, so a native fixture cannot
			// strand its own cleanup if a later assertion fails.
			t.Cleanup(unblock)
			ipcMode := "no-owner"
			var before func()
			var armed atomic.Bool
			if mode == "native" {
				ipcMode = "unsupported"
				before = func() {
					if armed.Load() {
						hold()
					}
				}
			}
			testcodexipc.Start(t, ipcMode, before)
			previous := harnessenv.RealShower
			harnessenv.RealShower = harnessenv.Shower{
				Holds: func(string) bool { return false },
				Open: func([]string) error {
					if mode == "open" {
						hold()
					}
					return errors.New("fixture open failure")
				},
			}
			t.Cleanup(func() { harnessenv.RealShower = previous })
			dir := t.TempDir()
			t.Setenv("DIBS_DIR", dir)
			queueMarker := filepath.Join(dir, "held-queue")
			if mode == "queue" {
				t.Setenv("DIBS_TEST_QUEUE_BLOCK", queueMarker)
			}
			trace := &engine.RequestStageTrace{}
			// Own cancellation explicitly: testing cancels t.Context before
			// cleanup, which would abort the exchange before our release/join.
			root, cancel := context.WithCancel(engine.WithWakeStageTrace(context.Background(), "worker", trace))
			var wrap func(engine.Ledger) engine.Ledger
			if mode == "ledger" {
				wrap = func(l engine.Ledger) engine.Ledger { return heldContactLedger{l, hold} }
			}
			srv, eng, _ := questionWithdrawalServerContext(t, dir, "2026-07-28", root, wrap)
			// LIFO: release/cancel before the server joins its wake workers,
			// and before restoring the app adapter or closing the IPC peer.
			t.Cleanup(func() {
				unblock()
				defer cancel()
				if mode != "native" {
					return
				}
				// The released unsupported-owner reply takes the real cold
				// queue/open/contact route. Its contact is a completion barrier;
				// do not cancel while the fixture is still writing that reply.
				ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if _, err := awaitInformationalContact(ctx, eng); err != nil {
					t.Errorf("setup: released native fallback did not finish: %v (%s)", err, trace)
				}
			})
			eng.SetWakeCommands(map[string]engine.WakeCommand{"codex": {Argv: []string{
				binary, "queue", "--thread", "{thread}", "--message", "{message}",
			}}})
			worker := toolCallWithMeta(t, srv, "register", map[string]any{
				"name": "worker", "session_id": testcodexipc.Thread, "harness": "Codex",
			}, map[string]any{SurfaceMetaKey: harnessenv.ChatGPTApp})
			if worker["token"] == nil {
				t.Fatalf("setup registration: %v", worker)
			}
			lead := questionWithdrawalOK(t, srv, "2026-07-28", "register", map[string]any{"name": "lead"})["token"]
			// Registration also observes app ownership. Do not stall that
			// setup exchange and later mistake its expired socket for send.
			armed.Store(true)
			n := questionWithdrawalOK(t, srv, "2026-07-28", "send", map[string]any{
				"token": lead, "to": "worker", "type": "notify", "priority": "high", "body": "fixture evidence",
			})["msg_serial"]
			if n == nil {
				t.Fatal("setup: actual send returned no serial")
			}
			setup, stopSetup := context.WithTimeout(t.Context(), 5*time.Second)
			defer stopSetup()
			if mode == "queue" {
				tick := time.NewTicker(time.Millisecond)
				defer tick.Stop()
				for {
					raw, err := os.ReadFile(queueMarker)
					if err == nil {
						pid, err := strconv.Atoi(string(raw))
						if err != nil || pid <= 1 {
							t.Fatalf("setup: queue marker did not name its child: %q", raw)
						}
						enterOnce.Do(func() { close(entered) })
						break
					}
					if !os.IsNotExist(err) {
						t.Fatal("setup: queue receipt:", err)
					}
					select {
					case <-setup.Done():
						t.Fatalf("setup: actual queue command was never entered (%s)", trace)
					case <-tick.C:
					}
				}
			}
			select {
			case <-entered:
			case <-setup.Done():
				t.Fatalf("setup: actual held %s edge was never entered (%s)", mode, trace)
			}
			ctx, stop := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer stop()
			started := time.Now()
			type observation struct {
				board core.Result
				err   error
			}
			observed := make(chan observation, 1)
			go func() {
				board, err := awaitInformationalContact(ctx, eng)
				observed <- observation{board, err}
			}()
			var board core.Result
			var err error
			select {
			case result := <-observed:
				board, err = result.board, result.err
			case <-time.After(500 * time.Millisecond):
				t.Fatal("contact observer outlived its deadline while a real I/O edge was held")
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("contact observer did not keep its deadline: %v after %s", err, time.Since(started))
			}
			report := informationalContactFailure(board, trace, err)
			want := map[string]string{
				"native": "native input observation", "queue": "queue command and receipt",
				"open": "app open / ownership", "ledger": "contact ledger append",
			}[mode]
			if !strings.Contains(report, "stage="+want+" elapsed=") || !strings.Contains(report, "goroutine ") {
				t.Fatalf("timeout did not identify held %s edge: %s", mode, report)
			}
			t.Logf("actual held %s edge: %s; observation deadline kept", mode, trace)
		})
	}
}
