// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package clocktrust

import (
	"testing"
	"time"
)

func TestCredentialClockRequiresTrustedUTCAndCannotMoveBack(t *testing.T) {
	var clock AccessClock
	if _, ok := clock.Now(); ok {
		t.Fatal("an unsynchronized fresh daemon gave a credential an age")
	}
	trusted := time.Date(2026, 12, 30, 18, 50, 42, 0, time.UTC)
	clock.Observe(trusted)
	before, ok := clock.Now()
	if !ok || before.Before(trusted) {
		t.Fatalf("trusted clock observation did not establish UTC: %v %v", before, ok)
	}
	clock.Observe(trusted.Add(-42 * time.Minute))
	after, ok := clock.Now()
	if !ok || after.Before(before) {
		t.Fatalf("backward correction lengthened credential lifetime: %s -> %s", before, after)
	}
}
