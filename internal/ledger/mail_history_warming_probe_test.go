// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"context"
	"io"
	"os"
	"runtime"
	"runtime/metrics"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

type historyWarmMeasurement struct {
	heap, marked, goal uint64
	seconds, p99       float64
}

// The allocation counters are written only by the private builder. The test reads the
// result after observing Ready through the index lock.
type historyWarmAllocations struct {
	firstBytes, lastBytes, lastRecord uint64
	peakBytes, peakFirst, peakRecords uint64
	windows                           uint64
	metric                            [1]metrics.Sample
}

func (a *historyWarmAllocations) sample(records uint64) {
	a.metric[0].Name = "/gc/heap/allocs:bytes"
	metrics.Read(a.metric[:])
	allocated := a.metric[0].Value.Uint64()
	if records == 0 {
		a.firstBytes, a.lastBytes = allocated, allocated
		return
	}
	windowRecords := records - a.lastRecord
	windowBytes := allocated - a.lastBytes
	if windowBytes*a.peakRecords > a.peakBytes*windowRecords || a.windows == 0 {
		a.peakBytes, a.peakFirst, a.peakRecords = windowBytes, a.lastRecord, windowRecords
	}
	a.lastBytes, a.lastRecord = allocated, records
	a.windows++
}

// Samples run between complete record batches on the builder goroutine. The
// collector can trace its shadow state while that goroutine is paused at a batch
// boundary. The timing and allocation arm uses its own copy of the ledger.
type historyWarmCheckpoints struct {
	points []uint64
	next   int
	peak   uint64
	live   [1]metrics.Sample
}

func newHistoryWarmCheckpoints(records uint64) historyWarmCheckpoints {
	windows := (records + historyBootstrapChunk - 1) / historyBootstrapChunk
	count := min(windows, 16)
	points := make([]uint64, count)
	for i := range count {
		window := 1 + i*(windows-1)/max(1, count-1)
		points[i] = min(window*historyBootstrapChunk, records)
	}
	return historyWarmCheckpoints{
		points: points, live: [1]metrics.Sample{{Name: "/gc/heap/live:bytes"}},
	}
}

func (m *historyWarmCheckpoints) sample(records uint64) {
	if m.next == len(m.points) || records != m.points[m.next] {
		return
	}
	runtime.GC()
	metrics.Read(m.live[:])
	m.peak = max(m.peak, m.live[0].Value.Uint64())
	m.next++
}

func assertWarmAllocationBudget(t *testing.T, mode string, count int, measured historyWarmAllocations) {
	t.Helper()
	type fixture struct {
		mode    string
		records int
	}
	// Highest allocation rate in any builder window on main e9d67897
	// (Go 1.27.5, darwin/arm64), rounded up to whole bytes per record.
	mainPeaks := map[fixture]uint64{
		{"simple", 100_000}:        7_614,
		{"simple", 1_000_000}:      10_332,
		{"simple", 2_000_000}:      10_234,
		{"many", 1_000_000}:        11_695,
		{"rich", 1_000_000}:        11_918,
		{"adopt-merge", 1_000_000}: 11_787,
		{"large-body", 100_000}:    62_411,
	}
	mainPeak, ok := mainPeaks[fixture{mode, count}]
	if !ok {
		t.Fatalf("setup: no warm allocation budget for %s at %d records", mode, count)
	}
	// Allow 25% above the measured peak, rounded up to the next KiB per
	// record, for process-wide runtime and foreground coordination costs.
	const kibibyte = 1 << 10
	withMargin := mainPeak + (mainPeak+3)/4
	budget := ((withMargin + kibibyte - 1) / kibibyte) * kibibyte
	peak := float64(measured.peakBytes) / float64(measured.peakRecords)
	passed := measured.peakBytes <= budget*measured.peakRecords
	t.Logf("HISTORY_WARM_ALLOCATION_BOUND first_record=%d records=%d peak_bytes_per_record=%.2f budget_bytes_per_record=%d accepted_pass=%t",
		measured.peakFirst+1, measured.peakRecords, peak, budget, passed)
	if !passed {
		t.Errorf("warming allocation exceeds the %s budget of %d bytes per record", mode, budget)
	}
}

// Each arm may append real coordination ops after replay, so it MUST get its
// own byte-identical copy. Setup I/O is outside both arms' replay timing.
func copyHistoryProbeLedger(t *testing.T, source, destination string) string {
	t.Helper()
	in, err := os.Open(source) // #nosec G304 -- hosted fixture only
	if err != nil {
		t.Fatal("setup: paired source:", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // #nosec G304 -- hosted fixture only
	if err != nil {
		t.Fatal("setup: paired copy:", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal("setup: identical paired ledger copy:", err)
	}
	if err := out.Close(); err != nil {
		t.Fatal("setup:", err)
	}
	return destination
}

// Actual coordination ops overlap the serving-triggered builder. The probe
// allows an initial check-in and one more for every 256 records folded from
// the fixed fixture. A slow sync or reader cannot turn the same measurement
// into a much larger foreground workload by keeping the timer ticking.
// The timer still samples the heap and limits how often the probe sends.
func measureProductionWarm(
	t *testing.T, ctx context.Context, eng *engine.Engine, l *Ledger, records uint64,
	warm historyWarmMeasurement, marked []metrics.Sample,
) historyWarmMeasurement {
	t.Helper()
	const recordsPerCheckIn = 256
	var actor, token string
	// Fixture party-00 always survives every workload, including merges.
	if records >= 100 {
		actor, token = "party-00", "party-00"
	}
	started := time.Now()
	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	var latencies []float64
	var mem runtime.MemStats
	for {
		runtime.ReadMemStats(&mem)
		metrics.Read(marked)
		warm.heap = max(warm.heap, mem.HeapAlloc)
		warm.marked = max(warm.marked, marked[0].Value.Uint64())
		warm.goal = max(warm.goal, mem.NextGC)
		m := l.mail.Measurement()
		if m.Failed {
			t.Fatal("setup: background builder failed")
		}
		if m.Ready {
			break
		}
		checkInsAllowed := 1 + min(m.BuiltSerial, records)/recordsPerCheckIn
		if token != "" && uint64(len(latencies)) < checkInsAllowed {
			// The rate limiter is unrelated to builder latency. Refill through
			// its real writer query before timing an unchanged coordination op.
			if err := eng.SetRateTokens(ctx, actor, 30); err != nil {
				t.Fatal("setup:", err)
			}
			at := time.Now()
			res, err := eng.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: token})
			latencies = append(latencies, time.Since(at).Seconds())
			if err != nil || res["error"] != nil {
				t.Fatal("setup: real warming coordination op failed:", err, res)
			}
		}
		select {
		case <-deadline.C:
			t.Fatal("warm builder did not finish; writer starvation has not been ruled out")
		case <-tick.C:
		}
	}
	slices.Sort(latencies)
	if len(latencies) > 0 {
		warm.p99 = latencies[(len(latencies)-1)*99/100]
	} else if records >= 1_000_000 {
		t.Fatal("probe did not measure a coordination op during warm-up")
	}
	maxCheckIns := 1 + records/recordsPerCheckIn
	if uint64(len(latencies)) > maxCheckIns {
		t.Errorf("probe performed %d check-ins for %d records, above the %d check-in budget", len(latencies), records, maxCheckIns)
	}
	t.Logf("HISTORY_WARMING_COORDINATION samples=%d p99_seconds=%.9f max_samples=%d", len(latencies), warm.p99, maxCheckIns)
	warm.seconds = time.Since(started).Seconds()
	return warm
}
