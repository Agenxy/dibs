// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMainCodeRunsRealGoJSON(t *testing.T) {
	for _, mode := range []string{"pass", "fail", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DIBS_TIMINGS_FIXTURE", mode)
			name := filepath.Join(t.TempDir(), "real-go.jsonl")
			var output, diagnostics bytes.Buffer
			code := mainCode(t.Context(), []string{
				"-json-out", name, "--", "-count=1", "-timeout=2s", "./testdata/suite",
			}, &output, &diagnostics)
			want := 1
			if mode == "pass" {
				want = 0
			}
			if code != want {
				t.Fatalf("real Go status changed: mode=%s code=%d output=%s diagnostics=%s", mode, code, &output, &diagnostics)
			}
			raw, err := os.ReadFile(name)
			if err != nil || !bytes.Contains(raw, []byte("TestRealTimingFixture")) {
				t.Fatal("real test artifact missing", err)
			}
			if mode == "pass" {
				if strings.Contains(output.String(), "real Go JSON fixture output") {
					t.Fatal("passing chatter escaped the artifact")
				}
				return
			}
			for _, text := range []string{"Slowest tests by package", "TestRealTimingFixture", "real Go JSON fixture output"} {
				if !strings.Contains(output.String(), text) {
					t.Fatalf("real failure lost %q: output=%s diagnostics=%s", text, &output, &diagnostics)
				}
			}
			if mode == "timeout" && !strings.Contains(output.String(), "[unfinished]") {
				t.Fatal("real timeout did not retain the unfinished test", &output)
			}
		})
	}
}
