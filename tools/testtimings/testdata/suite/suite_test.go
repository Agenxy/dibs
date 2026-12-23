// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package suite

import (
	"os"
	"testing"
	"time"
)

func TestRealTimingFixture(t *testing.T) {
	t.Log("real Go JSON fixture output")
	switch os.Getenv("DIBS_TIMINGS_FIXTURE") {
	case "fail":
		t.Fatal("intentional real fixture failure")
	case "timeout":
		time.Sleep(time.Hour) // The child's own go test deadline, not the wrapper, ends this.
	}
}
