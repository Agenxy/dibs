// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// These are static workflow properties. Execution/status forwarding is tested
// through the real command construction and subprocess path in run_test.go.
func TestRiscvWorkflowKeepsItsOriginalGateAndBuildsReporterNatively(t *testing.T) {
	body, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, job, ok := strings.Cut(string(body), "  linux-riscv64:\n")
	if !ok {
		t.Fatal("RISC-V job missing")
	}
	job, _, ok = strings.Cut(job, "  windows:\n")
	if !ok || !strings.Contains(job, "timeout-minutes: 15") {
		t.Fatal("RISC-V job deadline changed")
	}
	_, native, ok := strings.Cut(job, "      - name: build native test timing reporter\n")
	if !ok {
		t.Fatal("native reporter build missing")
	}
	native, target, ok := strings.Cut(native, "      - name: build and run RISC-V tests under QEMU\n")
	if !ok || strings.Contains(native, "GOARCH") || strings.Contains(native, "GOOS") ||
		!strings.Contains(native, "go build -o") {
		t.Fatal("reporter would be cross-compiled instead of built for the host")
	}
	for _, want := range []string{"CGO_ENABLED: '0'", "GOOS: linux", "GOARCH: riscv64"} {
		if !strings.Contains(target, want) {
			t.Fatal("target environment changed:", want)
		}
	}
	command, _, ok := strings.Cut(target, "      - name: retain RISC-V timing evidence\n")
	if !ok || !strings.Contains(target, "if: always()") || !strings.Contains(target, "riscv-tests.jsonl") {
		t.Fatal("pass/fail timing artifact missing")
	}
	_, command, ok = strings.Cut(command, "run: >-\n")
	words := strings.Fields(command)
	want := []string{
		"-exec", "qemu-riscv64", "-count=1", "-timeout=5m",
		"./internal/core", "./internal/ledger", "./internal/boardconfig",
	}
	if !ok || len(words) < len(want) || !slices.Equal(words[len(words)-len(want):], want) {
		t.Fatal("RISC-V selection, count or timeout changed:", words)
	}
}
