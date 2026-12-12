// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/plugins"
)

// Replace only the external process/report I/O. The real startup monitor
// must use the report to deliver a notice through the board.
func installCodexTrustFixture() {
	bin := os.Getenv("DIBS_TEST_HOOK_RUNTIME")
	if bin == "" {
		return
	}
	codexTrustObserver = func() *codexTrustWatch {
		w := newCodexTrustWatch()
		w.resolve = func() string { return bin }
		w.inspect = func(context.Context) (plugins.CodexHookReport, error) {
			var report plugins.CodexHookReport
			b, err := os.ReadFile(os.Getenv("DIBS_TEST_HOOK_REPORT"))
			if err != nil {
				return report, err
			}
			err = json.Unmarshal(b, &report)
			return report, err
		}
		return w
	}
}

func TestDaemonStartupReportsUnchangedHookTrustLoss(t *testing.T) {
	home := t.TempDir()
	plugin, ok := plugins.For("codex")
	if !ok {
		t.Fatal("missing shipped Codex plugin fixture")
	}
	if err := os.WriteFile(filepath.Join(home, "hooks.json"), []byte(plugin.Files["hooks.json"]), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "fixture-runtime")
	if err := os.WriteFile(bin, []byte("fixture runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	report := plugins.CodexHookReport{Binary: bin, Hooks: []plugins.CodexHookApproval{{Event: "Stop", Trust: "modified", ShippedContent: true}}}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "report.json")
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := qShortDir(t)
	_, stop, logs := qStartBoardCaptured(t, dir, "DIBS_TEST_HOOK_RUNTIME="+bin, "DIBS_TEST_HOOK_REPORT="+file,
		"CODEX_HOME="+home, "DIBS_NOTIFY=off")
	deadline := time.After(5 * time.Second)
	for !clientDriftNoticeInLedger(dir, "Dibs hooks as modified", "dibs codex-hooks --trust") {
		select {
		case <-deadline:
			stop()
			t.Fatalf("actual daemon startup did not deliver a hook approval notice to the board: %s", logs())
		case <-time.After(20 * time.Millisecond):
		}
	}
	stop()
}

func clientDriftNoticeInLedger(dir, symptom, command string) bool {
	node, err := os.ReadFile(filepath.Join(dir, "node_id"))
	if err != nil {
		return false
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		return false
	}
	reader, err := ledger.OpenReadOnly(filepath.Join(dir, "ledger.jsonl"), strings.TrimSpace(string(node)), box)
	if err != nil {
		return false
	}
	defer func() { _ = reader.Close() }()
	state := core.NewState(strings.TrimSpace(string(node)), core.DefaultLimits())
	if _, err := reader.Replay(state); err != nil {
		return false
	}
	for _, msg := range state.Messages {
		recipient := state.Agents[msg.To]
		if recipient != nil && strings.HasPrefix(recipient.Nonce, "human:") &&
			strings.Contains(msg.Body, symptom) && strings.Contains(msg.Body, command) {
			return true
		}
	}
	return false
}

func TestCodexTrustProbeRunsOncePerRuntimeIdentity(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex")
	write := func(value string) {
		t.Helper()
		if err := os.WriteFile(bin, []byte(value), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("old")
	calls := 0
	status := "modified"
	inputs := "config-a"
	queryFails := false
	w := codexTrustWatch{resolve: func() string { return bin }, inputs: func() string { return inputs }, inspect: func(context.Context) (plugins.CodexHookReport, error) {
		calls++
		if queryFails {
			return plugins.CodexHookReport{}, errors.New("fixture unavailable")
		}
		return plugins.CodexHookReport{Binary: bin, Hooks: []plugins.CodexHookApproval{
			{Event: "Stop", Trust: status, ShippedContent: true},
			{Event: "SessionStart", Trust: status, ShippedContent: false},
		}}, nil
	}}
	first := w.observe(t.Context())
	if len(first) != 2 || calls != 1 {
		t.Fatalf("startup report: %v queries=%d", first, calls)
	}
	if !strings.Contains(first[0].fix, "dibs codex-hooks --trust") ||
		strings.Contains(first[1].fix, "dibs codex-hooks --trust") {
		t.Fatalf("the warning did not distinguish shipped and changed hooks: %v", first)
	}
	_ = w.observe(t.Context())
	if calls != 1 {
		t.Fatal("unchanged executable repeated an app-server query")
	}
	write("new runtime")
	second := w.observe(t.Context())
	if calls != 2 || len(second) != 2 || first[0].kind == second[0].kind {
		t.Fatal("runtime replacement did not create a fresh alert identity")
	}
	status = "trusted"
	inputs = "config-b"
	if got := w.observe(t.Context()); len(got) != 0 || calls != 3 || w.approval.key != "clear" {
		t.Fatal("the same runtime did not observe recovered trust after a configuration change", got, calls)
	}
	queryFails = true
	write("unverifiable new runtime")
	if got := w.observe(t.Context()); len(got) != 1 || !strings.Contains(got[0].what, "could not be verified") {
		t.Fatal("unknown hook state was silently approved", got)
	}
}
