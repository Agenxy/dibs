// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestTimingProcess(_ *testing.T) {
	mode := os.Getenv("DIBS_TIMINGS_HELPER")
	if mode == "" {
		return
	}
	if mode == "empty" {
		os.Exit(0)
	}
	if mode == "corrupt" {
		fmt.Print("not-json\n")
		os.Exit(0)
	}
	fmt.Println(`{"Time":"2026-12-23T00:00:00Z","Action":"run","Package":"fixture","Test":"TestCase"}`)
	fmt.Println(`{"Action":"output","Package":"fixture","Test":"TestCase","Output":"fixture assertion detail\n"}`)
	if mode == "pass" {
		fmt.Println(`{"Action":"pass","Package":"fixture","Test":"TestCase","Elapsed":1.5}`)
		fmt.Println(`{"Action":"output","Package":"fixture","Output":"ok fixture\n"}`)
		fmt.Println(`{"Action":"pass","Package":"fixture"}`)
		os.Exit(0)
	}
	if mode == "no-package-end" {
		fmt.Println(`{"Action":"pass","Package":"fixture","Test":"TestCase","Elapsed":1.5}`)
		os.Exit(0)
	}
	if mode == "partial" {
		fmt.Print(`{"Action":`)
		os.Exit(0)
	}
	if mode == "missing-end" {
		fmt.Println(`{"Action":"pass","Package":"fixture"}`)
		os.Exit(0)
	}
	fmt.Println(`{"Time":"2026-12-23T00:00:05Z","Action":"fail","Package":"fixture","Elapsed":5}`)
	if mode == "false-green" {
		os.Exit(0)
	}
	os.Exit(7)
}

func TestExecutePreservesChildStatusAndPrintsTimeoutEvidence(t *testing.T) {
	for _, mode := range []string{
		"pass", "timeout", "corrupt", "partial", "false-green", "missing-end", "empty", "no-package-end",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DIBS_TIMINGS_HELPER", mode)
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			log, err := os.CreateTemp(t.TempDir(), "events-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = log.Close() }()
			var output, diagnostics bytes.Buffer
			code, err := execute(t.Context(), []string{self, "-test.run=^TestTimingProcess$"}, log, 10, &output, &diagnostics)
			switch mode {
			case "pass":
				if code != 0 || err != nil || output.String() != "ok fixture\n" {
					t.Fatalf("passing child changed: code=%d err=%v output=%s", code, err, &output)
				}
			case "timeout":
				if code != 7 || err == nil || !strings.Contains(output.String(), "5.000s  TestCase  [unfinished]") ||
					!strings.Contains(output.String(), "fixture assertion detail") {
					t.Fatalf("failure evidence/status lost: code=%d err=%v output=%s", code, err, &output)
				}
			case "corrupt", "partial", "false-green", "missing-end", "empty", "no-package-end":
				if code == 0 || err == nil {
					t.Fatal("corrupt or truncated JSON was reported green", code, err)
				}
			}
			if info, err := log.Stat(); err != nil || info.Size() == 0 && mode != "empty" {
				t.Fatal("missing raw artifact", err)
			}
		})
	}
}

func TestMainCodeForwardsGateArgumentsWithoutRunningAnotherSuite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // Observe the real construction, but never start a package-wide run.
	want := []string{
		"test", "-json", "-exec", "qemu-riscv64", "-count=1", "-timeout=5m",
		"./internal/core", "./internal/ledger", "./internal/boardconfig",
	}
	var called int
	restore := procexec.ObserveCommandArgs(func(name string, args []string) {
		called++
		if strings.TrimSuffix(filepath.Base(name), ".exe") != "go" || !slices.Equal(args, want) {
			t.Errorf("gate command changed: %s %q", name, args)
		}
	})
	defer restore()
	name := filepath.Join(t.TempDir(), "raw.jsonl")
	args := append([]string{"-json-out", name, "--"}, want[2:]...)
	var output, diagnostics bytes.Buffer
	if code := mainCode(ctx, args, &output, &diagnostics); code == 0 || called != 1 {
		t.Fatalf("cancelled child or command construction changed: code=%d called=%d", code, called)
	}
	if code := mainCode(ctx, args, &output, &diagnostics); code == 0 || called != 1 {
		t.Fatal("existing artifact was overwritten or a second producer started")
	}
}

func TestReportModeAndArgumentErrorsNeverConstructAChild(t *testing.T) {
	name := filepath.Join(t.TempDir(), "events.jsonl")
	if err := os.WriteFile(name, []byte("{\"Package\":\"saved\",\"Test\":\"TestSaved\",\"Action\":\"pass\",\"Elapsed\":2}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	restore := procexec.ObserveCommands(func(name string) { t.Errorf("unexpected child construction: %s", name) })
	defer restore()
	for _, args := range [][]string{{"-help"}, {"-report", name}, {"-limit", "0"}, {}, {"-report", name, "./internal/core"}} {
		var output, diagnostics bytes.Buffer
		code := mainCode(t.Context(), args, &output, &diagnostics)
		if len(args) == 1 || len(args) == 2 && args[0] == "-report" {
			if code != 0 {
				t.Fatal("offline/help command failed", args, code, &diagnostics)
			}
		} else if code == 0 {
			t.Fatal("bad arguments succeeded", args)
		}
		if len(args) == 2 && args[0] == "-report" && !strings.Contains(output.String(), "2.000s  TestSaved") {
			t.Fatal("offline ranking missing", &output)
		}
	}
}
