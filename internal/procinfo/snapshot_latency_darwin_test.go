// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package procinfo

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

// Opt-in native measurement; no process identities, arguments or environment
// contents are logged. Run both native and race binaries alongside the gate.
func TestSnapshotLatencyProbe(t *testing.T) {
	if os.Getenv("DIBS_TEST_SNAPSHOT_LATENCY") != "1" {
		return
	}
	children, err := strconv.Atoi(os.Getenv("DIBS_TEST_SNAPSHOT_CHILDREN"))
	if err != nil || children < 0 || children > 256 {
		t.Fatal("setup: DIBS_TEST_SNAPSHOT_CHILDREN must be 0..256")
	}
	ctx, cancel := context.WithCancel(t.Context())
	var commands []*exec.Cmd
	t.Cleanup(func() {
		cancel()
		for _, cmd := range commands {
			_ = cmd.Wait() // our sleeping children are deliberately cancelled
		}
	})
	for range children {
		cmd := procexec.Command(ctx, "/bin/sleep", "120")
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		if err := cmd.Start(); err != nil {
			t.Fatalf("setup: start load child %d: %v", len(commands), err)
		}
		commands = append(commands, cmd)
	}
	var durations []time.Duration
	minRows, maxRows, failures := int(^uint(0)>>1), 0, 0
	var total time.Duration
	started := time.Now()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for time.Since(started) < 10*time.Second {
		call, stop := context.WithTimeout(ctx, time.Second)
		before := time.Now()
		rows, err := Snapshot(call)
		elapsed := time.Since(before)
		stop()
		durations = append(durations, elapsed)
		total += elapsed
		if err != nil {
			failures++
			t.Logf("snapshot returned after %s: %v", elapsed, err)
		} else {
			minRows, maxRows = min(minRows, len(rows)), max(maxRows, len(rows))
		}
		<-tick.C
	}
	slices.Sort(durations)
	percentile := func(p int) float64 {
		return float64(durations[(len(durations)-1)*p/100]) / float64(time.Millisecond)
	}
	report := map[string]any{
		"go": runtime.Version(), "native": Native, "children": len(commands),
		"samples": len(durations), "failures": failures, "rows_min": minRows, "rows_max": maxRows,
		"p50_ms": percentile(50), "p95_ms": percentile(95), "p99_ms": percentile(99),
		"max_ms": percentile(100), "mean_ms": float64(total) / float64(len(durations)) / float64(time.Millisecond),
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot latency: %s", raw)
	if failures != 0 {
		t.Fatalf("%d snapshot calls failed; do not classify them as successful low latency", failures)
	}
}
