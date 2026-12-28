// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "testing"

// Every declaration compares its references with every other agent's, and
// replay repeats each comparison. Building the replacer per reference was nine
// tenths of all memory a start allocated on a real board (issue 998).
func TestNormalizingAReferenceIsCheap(t *testing.T) {
	const raw = " Agenxy/Dibs #998 "
	if got := normRef(raw); got != "agenxy:dibs998" {
		t.Fatalf("setup: normRef = %q", got)
	}
	if allocs := testing.AllocsPerRun(100, func() { _ = normRef(raw) }); allocs > 3 {
		t.Errorf("normalizing one reference made %.0f allocations", allocs)
	}
}
