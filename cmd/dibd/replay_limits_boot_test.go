// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

// Enter run(), not just Replay: a lower limit must still let the actual daemon
// open its ledger and reach serving. Historical registrations intentionally
// have no FullBoardPolicy: older writers did not record a capacity decision.
func TestDaemonBootsAfterLoweringLimits(t *testing.T) {
	if os.Getenv("DIBS_LIMIT_BOOT_CHILD") == "1" {
		os.Args = strings.Split(os.Getenv("DIBS_LIMIT_BOOT_ARGS"), "\n")
		flag.CommandLine = flag.NewFlagSet("dibd", flag.ContinueOnError)
		if err := run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, tc := range []struct {
		name, low string
		spaces    bool
	}{
		{"agents", "max_agents = 1\n", false},
		{"persistent", "max_agents = 8\nmax_persistent_agents = 1\n", false},
		{"spaces", "max_agents = 1\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := privateDaemonFixtureDir(t)
			writeLimitBootLedger(t, dir, tc.spaces)
			bootWith := func(limits string) {
				t.Helper()
				config := "insecure_plaintext = true\n[limits]\n" + limits
				if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte(config), 0o600); err != nil {
					t.Fatal(err)
				}
				bootLimitLedger(t, dir)
			}
			bootWith("max_agents = 8\nmax_persistent_agents = 8\n")
			bootWith(tc.low)
		})
	}
}

func writeLimitBootLedger(t *testing.T, dir string, spaces bool) {
	t.Helper()
	const node = "limit-boot"
	if err := os.WriteFile(filepath.Join(dir, "node_id"), []byte(node), 0o600); err != nil {
		t.Fatal(err)
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), node, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	limits := core.DefaultLimits()
	limits.MaxAgents, limits.MaxPersistentAgents = 8, 8
	state := core.NewState(node, limits)
	appendOp := func(op *core.Op) {
		t.Helper()
		now := time.Now()
		if err := state.Admit(op); err != nil {
			t.Fatalf("fixture admission: %v", err)
		}
		before := state.Serial
		if _, _, err := state.Apply(op, now); err != nil {
			t.Fatalf("fixture apply: %v", err)
		}
		if state.Serial != before+1 {
			t.Fatal("fixture operation did not advance exactly one serial")
		}
		if err := journal.Append(state.Serial, now, op); err != nil {
			t.Fatal(err)
		}
	}
	count := 3
	if spaces {
		count = 1
	}
	for i := range count {
		appendOp(&core.Op{
			Kind: core.OpRegister, Name: fmt.Sprintf("worker-%d", i),
			AgentKind: core.KindPersistent, Nonce: fmt.Sprintf("fixture-nonce-%d", i), NewToken: fmt.Sprintf("token-%d", i),
		})
	}
	if spaces {
		appendOp(&core.Op{Kind: core.OpAckBoard, Token: "token-0"})
		for i := range 3 {
			appendOp(&core.Op{Kind: core.OpSpaceOpen, Token: "token-0", Space: fmt.Sprintf("work-%d", i), Text: "fixture"})
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
}

func bootLimitLedger(t *testing.T, dir string) {
	t.Helper()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestDaemonBootsAfterLoweringLimits$")
	args := []string{"dibd", "--dir", dir, "--addr", port.Addr, "--allow-parallel"}
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_NOTIFY=off", "GORACE=atexit_sleep_ms=0",
		"DIBS_LIMIT_BOOT_CHILD=1", "DIBS_LIMIT_BOOT_ARGS="+strings.Join(args, "\n"))
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	port.Release(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var lines []string
	ready := false
	scanner := bufio.NewScanner(pipe)
	for scanner.Scan() {
		line := scanner.Text()
		lines = append(lines, line)
		if strings.Contains(line, "dibd up") {
			ready = true
			break
		}
	}
	cancel()
	_ = cmd.Wait()
	if !ready {
		t.Fatalf("daemon refused ledger after configured limit change: %s", strings.Join(lines, "\n"))
	}
}
