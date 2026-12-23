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
	case "buried-failure":
		t.Run("child", func(t *testing.T) {
			t.Cleanup(func() { t.Log("failed child cleanup receipt") })
			t.Fatal("failed child assertion receipt")
		})
	}
}

func TestTwo(t *testing.T) {
	if os.Getenv("DIBS_SHARD_FIXTURE_MODE") == "buried-failure" {
		for range 32 {
			t.Log(strings.Repeat("later passing fixture output ", 32))
		}
	}
}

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
