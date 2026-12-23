// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"testing"
	"time"
)

// Failure-only context for the matrix's Codex cases. No timer, receipt,
// assertion or passing-path log is added by these diagnostics.
type wake835CodexDiagnostic struct {
	stage             string
	started, deadline time.Time
	receipt           wake835Receipt
	receiptSeen       bool
	inputs            func() []map[string]any
	reported          bool
}

func (d *wake835CodexDiagnostic) observe(receipt wake835Receipt) {
	d.receipt, d.receiptSeen = receipt, true
}

func (d *wake835CodexDiagnostic) details(now time.Time) string {
	var inputs any = "app not started"
	if d.inputs != nil {
		inputs = d.inputs()
	}
	return fmt.Sprintf("stage=%s elapsed=%s deadline=%s remaining=%s receipt_seen=%t "+
		"NativeDelivery=%q status=%d OK=%t app.Inputs()=%v",
		d.stage, now.Sub(d.started).Round(time.Millisecond), d.deadline.Format(time.RFC3339Nano),
		d.deadline.Sub(now).Round(time.Millisecond), d.receiptSeen,
		d.receipt.result.NativeDelivery, d.receipt.status, d.receipt.result.OK, inputs)
}

func (d *wake835CodexDiagnostic) fatalf(t *testing.T, format string, args ...any) {
	t.Helper()
	d.reported = true
	t.Fatalf("%s; %s", fmt.Sprintf(format, args...), d.details(time.Now()))
}

type wake835FailureLogger interface {
	Helper()
	Failed() bool
	Logf(string, ...any)
}

// Shared fixture helpers can fail before returning to the case. Capture
// that stage during Goexit, and cleanup failures after the body returned.
func (d *wake835CodexDiagnostic) logFailure(t wake835FailureLogger) {
	t.Helper()
	if !t.Failed() {
		return
	}
	if d.reported {
		return
	}
	d.reported = true
	t.Logf("Codex fixture failure context: %s", d.details(time.Now()))
}
