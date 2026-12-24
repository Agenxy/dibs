// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestUsageAttemptReceiptDoesNotInventInputAcceptance(t *testing.T) {
	cases := []struct {
		name     string
		plan     wakePlan
		ok       bool
		status   string
		accepted bool
		result   string
	}{
		{"preflight", wakePlan{usageProbe: true}, true, "not_attempted", false, ""},
		{"settled", wakePlan{usageProbe: true, usageAttempted: true, nativeOutcome: &wakeexec.NativeOutcome{OK: true, Settled: true, Disposition: "settled"}}, true, "attempted", false, "settled"},
		{"deferred", wakePlan{usageProbe: true, usageAttempted: true, argv: []string{"fixture"}, commandOutcome: wakeexec.CommandOutcome{Deferred: true}}, false, "attempted", false, "deferred"},
		{"native accepted", wakePlan{usageProbe: true, usageAttempted: true, nativeOutcome: &wakeexec.NativeOutcome{OK: true, Disposition: "accepted"}}, true, "attempted", true, "accepted"},
		{"queue retained", wakePlan{usageProbe: true, usageAttempted: true, argv: []string{"fixture"}, nativeOutcome: &wakeexec.NativeOutcome{Disposition: "unloaded"}, queueOutcome: &wakeexec.QueueObservation{Admission: "retained", Pending: "pending"}}, true, "attempted", true, "retained"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := usageAttemptView(core.Result{}, c.plan, c.ok)
			if v["usage_wake"] != c.status || v["accepted"] != c.accepted {
				t.Fatalf("false delivery claim: %v", v)
			}
			if c.result != "" && v["result"] != c.result {
				t.Fatalf("lost actual adapter result: %v", v)
			}
			if c.status == "not_attempted" && v["route"] != nil {
				t.Fatalf("preflight invented an executed route: %v", v)
			}
		})
	}
}
