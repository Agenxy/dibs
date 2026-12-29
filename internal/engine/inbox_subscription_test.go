// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestRecoveryWatchOnAnotherConnection(t *testing.T) {
	source := &core.Agent{ID: "source", CreatedSerial: 1}
	replacement := &core.Agent{ID: "replacement", CreatedSerial: 2}
	var observed recoveryObservation
	observed.openSubscription(source, "source-bridge")
	observed.openSubscription(replacement, "replacement-bridge")

	fault := observed.subscriptionRefusal(source, replacement)
	if fault == nil || fault.Code != "E_AGENT_LIVE" ||
		!strings.Contains(fault.Msg, "another connection") ||
		!strings.Contains(fault.Hint, "ask the operator of the other connection") {
		t.Fatalf("want actionable refusal for another connection, got %v", fault)
	}
	for _, label := range []string{"source-bridge", "replacement-bridge"} {
		if strings.Contains(fault.Msg+fault.Hint, label) {
			t.Fatal("the public refusal disclosed a bridge label")
		}
	}
}
