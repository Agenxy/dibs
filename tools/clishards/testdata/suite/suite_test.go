// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package fixture

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	listing := false
	for _, arg := range os.Args {
		listing = listing || strings.HasPrefix(arg, "-test.list")
	}
	mode := os.Getenv("DIBS_SHARD_FIXTURE_MODE")
	if !listing && mode == "drop" {
		os.Exit(0)
	}
	code := m.Run()
	if !listing && mode == "duplicate" {
		code |= m.Run()
	}
	if !listing && mode == "false-success" {
		code = 0
	}
	os.Exit(code)
}

func TestOne(t *testing.T) {
	switch os.Getenv("DIBS_SHARD_FIXTURE_MODE") {
	case "fail", "false-success":
		t.Fatal("expected failing shard")
	case "panic":
		panic("expected panicking shard")
	}
}

func TestTwo(_ *testing.T) {}

func FuzzSeeds(f *testing.F) {
	f.Add(7)
	f.Fuzz(func(t *testing.T, value int) {
		if os.Getenv("DIBS_SHARD_FIXTURE_MODE") == "fuzzfail" {
			t.Fatal("expected seed failure")
		}
		t.Logf("seed exercised: %d", value)
	})
}

func Example() {
	fmt.Println("example")
	// Output: example
}

func BenchmarkMustNotRun(_ *testing.B) { panic("ordinary tests must not execute benchmarks") }
