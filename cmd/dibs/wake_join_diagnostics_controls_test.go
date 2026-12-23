// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestWake835FailureDetailsNameObservedState(t *testing.T) {
	start := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	d := wake835CodexDiagnostic{
		stage: "native-receipt", started: start, deadline: start.Add(14 * time.Second),
		inputs: func() []map[string]any { return []map[string]any{{"method": "thread-follower-start-turn"}} },
	}
	d.observe(wake835Receipt{result: engine.WakeResult{NativeDelivery: "accepted", OK: true}, status: 200})
	got := d.details(start.Add(4 * time.Second))
	for _, want := range []string{
		"stage=native-receipt", "elapsed=4s", "deadline=2026-12-22T00:00:14Z", "remaining=10s",
		`receipt_seen=true NativeDelivery="accepted" status=200 OK=true`, "app.Inputs()=[map[method:thread-follower-start-turn]]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("failure detail lacks %q: %s", want, got)
		}
	}
	d.inputs, d.receiptSeen = nil, false
	if got := d.details(start); !strings.Contains(got, "app not started") || !strings.Contains(got, "receipt_seen=false") {
		t.Fatalf("early setup must distinguish absent app/receipt: %s", got)
	}
}

type wake835DiagnosticLog struct {
	failed bool
	lines  []string
}

func (*wake835DiagnosticLog) Helper()        {}
func (l *wake835DiagnosticLog) Failed() bool { return l.failed }
func (l *wake835DiagnosticLog) Logf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func TestWake835DiagnosticsAreSilentUntilFailure(t *testing.T) {
	d := wake835CodexDiagnostic{stage: "bridge-attach", inputs: func() []map[string]any {
		t.Fatal("passing diagnostics must not inspect app inputs")
		return nil
	}}
	log := &wake835DiagnosticLog{}
	d.logFailure(log)
	if len(log.lines) != 0 || d.reported {
		t.Fatal("passing path emitted or consumed diagnostics")
	}
	d.inputs, log.failed = nil, true
	d.logFailure(log)
	d.logFailure(log)
	if len(log.lines) != 1 || !strings.Contains(log.lines[0], "stage=bridge-attach") {
		t.Fatalf("body/cleanup failure should report once with its stage: %v", log.lines)
	}
}

func TestWake835DiagnosticsSurviveFixtureFailurePaths(t *testing.T) {
	const key = "DIBS_TEST_WAKE835_DIAGNOSTIC_FAILURE"
	if mode := os.Getenv(key); mode != "" {
		parent := t
		t.Run("case", func(t *testing.T) {
			start := time.Now()
			d := wake835CodexDiagnostic{stage: mode, started: start, deadline: start.Add(14 * time.Second)}
			defer d.logFailure(t)
			t.Cleanup(func() { d.logFailure(t) })
			switch mode {
			case "helper-fatal":
				t.Fatal("controlled delegated helper failure")
			case "cleanup-error":
				t.Cleanup(func() { t.Error("controlled cleanup failure") })
			case "parent-already-failed":
				parent.Error("controlled earlier sibling failure")
				fixture := hostHumanDaemonFixture{admin: func(testing.TB, string, ...string) string { return "credential" }}
				fixture.admin(t, "add", "fixture-host")
			}
		})
		return
	}
	for _, mode := range []string{"helper-fatal", "cleanup-error", "parent-already-failed"} {
		t.Run(mode, func(t *testing.T) {
			cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestWake835DiagnosticsSurviveFixtureFailurePaths$",
				"-test.v", "-test.timeout=10s")
			cmd.Env = append(os.Environ(), key+"="+mode)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("negative fixture control unexpectedly passed: %s", output)
			}
			if mode == "parent-already-failed" {
				if strings.Contains(string(output), "Codex fixture failure context:") {
					t.Fatalf("passing child logged an earlier sibling's failure: %s", output)
				}
				return
			}
			for _, want := range []string{"stage=" + mode, "elapsed=", "deadline=", "NativeDelivery=", "status=", "OK=", "app.Inputs()="} {
				if !strings.Contains(string(output), want) {
					t.Errorf("delegated failure lacks %q: %s", want, output)
				}
			}
		})
	}
}

func TestWake835AdminFailureUsesCallingTest(t *testing.T) {
	const key = "DIBS_TEST_WAKE835_ADMIN_CALLER"
	const continued = "parent continued after the failed admin child"
	if os.Getenv(key) == "1" {
		fixture := hostHumanRecoveryDaemon(t)
		if fixture.main.Timeout != 3*time.Second {
			t.Fatal("admin's existing three-second bound changed")
		}
		transport := fixture.main.Transport.(*http.Transport)
		t.Cleanup(transport.CloseIdleConnections)
		fixture.main.Transport = guestRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("controlled admin transport failure")
		})
		t.Run("caller", func(t *testing.T) {
			start := time.Now()
			diagnostic := wake835CodexDiagnostic{stage: "host-admin-add", started: start, deadline: start.Add(14 * time.Second)}
			defer diagnostic.logFailure(t)
			t.Cleanup(func() { diagnostic.logFailure(t) })
			fixture.admin(t, "add", "fixture-admin-caller")
		})
		t.Log(continued)
		return
	}
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestWake835AdminFailureUsesCallingTest$",
		"-test.v", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), key+"=1")
	output, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "controlled admin transport failure") {
		t.Fatalf("admin negative control did not reach the real helper's error: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), continued) || strings.Contains(string(output), "subtest may have called FailNow") {
		t.Fatalf("admin failed the fixture owner instead of its calling child:\n%s", output)
	}
	for _, want := range []string{"stage=host-admin-add", "elapsed=", "deadline=", "receipt_seen=false", "app not started"} {
		if !strings.Contains(string(output), want) {
			t.Errorf("real admin helper failure lacks %q: %s", want, output)
		}
	}
}
