package ledger

import (
	"os"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"testing"
)

type gcPoint struct {
	Serial, Records, Alloc, Inuse, Live, Goal, Stacks, Globals, Cycles, Total uint64
}

type heapEvidence struct {
	metrics                     []metrics.Sample
	rawPeak, goalPeak, livePeak gcPoint
	profileThreshold            uint64
}

func newHeapEvidence() *heapEvidence {
	return &heapEvidence{
		metrics: []metrics.Sample{
			{Name: "/gc/cycles/total:gc-cycles"},
			{Name: "/gc/heap/live:bytes"},
			{Name: "/gc/heap/goal:bytes"},
			{Name: "/gc/scan/stack:bytes"},
			{Name: "/gc/scan/globals:bytes"},
		},
		profileThreshold: 5_000_000,
	}
}

func (e *heapEvidence) observe(t *testing.T, mem *runtime.MemStats, serial, records uint64) {
	metrics.Read(e.metrics)
	if uint64(mem.NumGC) != e.metrics[0].Value.Uint64() {
		return
	}
	point := gcPoint{
		Serial: serial, Records: records, Alloc: mem.HeapAlloc, Inuse: mem.HeapInuse,
		Live: e.metrics[1].Value.Uint64(), Goal: e.metrics[2].Value.Uint64(),
		Stacks: e.metrics[3].Value.Uint64(), Globals: e.metrics[4].Value.Uint64(),
		Cycles: uint64(mem.NumGC), Total: mem.TotalAlloc,
	}
	if point.Alloc > e.rawPeak.Alloc {
		e.rawPeak = point
	}
	if point.Goal > e.goalPeak.Goal {
		e.goalPeak = point
	}
	if point.Live > e.livePeak.Live {
		e.livePeak = point
	}
	if path := os.Getenv("DIBS_GC_EVIDENCE_PROFILE"); path != "" && serial > 50_000 && point.Live > e.profileThreshold {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := pprof.WriteHeapProfile(f); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		e.profileThreshold = point.Live + 64<<10
		t.Logf("GC_PROFILE_CAPTURED %+v", point)
	}
}

func (e *heapEvidence) report(t *testing.T) {
	t.Logf("GC_EVIDENCE raw=%+v goal=%+v live=%+v", e.rawPeak, e.goalPeak, e.livePeak)
}
