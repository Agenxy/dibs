// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestRunnerRejectsLostRepeatedFailedAndPanickingTests(t *testing.T) {
	goTool, _ := fixtureTools(t)
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var compilations atomic.Int32
	restore := procexec.ObserveCommandArgs(func(_ string, args []string) {
		if len(args) > 0 && args[0] == "test" && slicesContain(args, "-c") {
			compilations.Add(1)
		}
	})
	t.Cleanup(restore)
	target, err := prepareSuite(t.Context(), goTool, dir, "./testdata/suite", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(target.Names) != 4 || slicesContain(target.Names, "BenchmarkMustNotRun") {
		t.Fatalf("compiled inventory omitted examples/fuzz or enabled benchmarks: %v", target.Names)
	}
	for _, mode := range []string{"normal", "drop", "duplicate", "fail", "panic", "fuzzfail", "false-success", "buried-failure"} {
		t.Run(mode, func(t *testing.T) {
			var output bytes.Buffer
			root := t.TempDir()
			shards := 3
			if mode == "buried-failure" {
				shards = 1 // The later passing test must evict the original failure from the shard tail.
			}
			err := runSuite(context.Background(), target, runOptions{
				Root: root, Env: append(os.Environ(), "DIBS_SHARD_FIXTURE_MODE="+mode),
				Timeout: time.Minute, Shards: shards, Output: &output,
			})
			if mode == "normal" {
				if err != nil {
					t.Fatal(err, &output)
				}
				assertSeedRuns(t, root)
				return
			}
			if err == nil {
				t.Fatalf("%s was reported as success: %s", mode, &output)
			}
			if !strings.Contains(err.Error(), "CLI shard") {
				t.Fatal("failure lost its shard", err)
			}
			if mode == "panic" && exitCode(err) != 2 || mode == "fail" && exitCode(err) != 1 {
				t.Fatal("failure/crash exit was not propagated", err)
			}
			if mode == "buried-failure" {
				assertBuriedFailureReported(t, output.String())
			}
		})
	}
	if compilations.Load() != 1 {
		t.Fatalf("suite compiled %d times, want once for all shards", compilations.Load())
	}
}

func assertBuriedFailureReported(t *testing.T, output string) {
	t.Helper()
	beforeTail, tail, found := strings.Cut(output, "CLI shard 1 last output:")
	if !found || !strings.Contains(tail, "later passing fixture output") {
		t.Fatal("setup: later passing output did not reach the shard tail")
	}
	lines := []string{"failed child assertion receipt", "failed child cleanup receipt"}
	for _, line := range lines {
		if strings.Contains(tail, line) {
			t.Fatalf("setup: failure %q still in the shard tail", line)
		}
	}
	for _, name := range []string{"TestOne/child", "TestOne"} {
		_, block, found := strings.Cut(beforeTail, "CLI shard 1 failing test "+name+":\n")
		block, _, _ = strings.Cut(block, "\nCLI shard ")
		for _, line := range lines {
			if !found || !strings.Contains(block, line) {
				t.Errorf("shard summary for %s lost %q", name, line)
			}
		}
		if strings.Contains(block, "later passing fixture output") {
			t.Errorf("shard summary for %s included a later test's output", name)
		}
	}
}

func slicesContain(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func assertSeedRuns(t *testing.T, root string) {
	t.Helper()
	var logs []byte
	paths, err := filepath.Glob(filepath.Join(root, "shard-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		logs = append(logs, body...)
	}
	for _, seed := range []string{"FuzzSeeds/seed#0", "FuzzSeeds/nine"} {
		if !bytes.Contains(logs, []byte(seed)) {
			t.Fatalf("normal go-test fuzz seed did not run: %s", seed)
		}
	}
}

func fixtureTools(t *testing.T) (string, string) {
	t.Helper()
	goTool := "go"
	command := procexec.Command(t.Context(), goTool, "tool", "-n", "test2json")
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return goTool, strings.TrimSpace(string(out))
}
