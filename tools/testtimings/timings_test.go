// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func timingEvent(pkg, name, action string, second int, elapsed *float64) testEvent {
	return testEvent{Package: pkg, Test: name, Action: action, Time: time.Unix(int64(second), 0), Elapsed: elapsed}
}

func seconds(n float64) *float64 { return &n }

func TestTimingsKeepsPackagesFailuresAndUnfinishedWorkSeparate(t *testing.T) {
	r := newTimings()
	for _, e := range []testEvent{
		timingEvent("core", "TestFast", "run", 1, nil),
		timingEvent("core", "TestFast", "pass", 30, seconds(0.125)),
		timingEvent("ledger", "TestEarlierCost", "run", 1, nil),
		timingEvent("ledger", "TestEarlierCost", "pass", 250, seconds(249)),
		timingEvent("ledger", "TestEncoding", "run", 268, nil),
		timingEvent("ledger", "TestEncoding/Unicode", "run", 295, nil),
		timingEvent("ledger", "", "fail", 300, seconds(300)),
	} {
		if err := r.observe(e); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := r.print(&out, 10); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"core:", "ledger:", "0.125s  TestFast  [pass]", "249.000s  TestEarlierCost  [pass]",
		"32.000s  TestEncoding  [unfinished]", "5.000s  TestEncoding/Unicode  [unfinished]", "nested rows overlap",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %s", want, got)
		}
	}
	if strings.Index(got, "TestEarlierCost") > strings.Index(got, "TestEncoding ") {
		t.Fatal("the timeout's active test displaced the actual earlier cost")
	}
	if !r.packages["ledger"].failed || r.packages["core"].failed {
		t.Fatal("package outcomes were conflated")
	}
}

func TestTimingsPreservesUnknownZeroRepeatedAndTiedResults(t *testing.T) {
	r := newTimings()
	for _, e := range []testEvent{
		{Package: "p", Test: "TestUnknown", Action: "run"},
		{Package: "p", Test: "TestNoElapsed", Action: "pass"},
		timingEvent("p", "TestZero", "pass", 10, seconds(0)),
		timingEvent("p", "TestB", "pass", 10, seconds(2)),
		timingEvent("p", "TestA", "pass", 10, seconds(2)),
		timingEvent("p", "TestA", "run", 11, nil),
		timingEvent("p", "TestA", "pass", 12, seconds(1)),
		{Package: "empty", Action: "fail"},
	} {
		if err := r.observe(e); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := r.print(&out, 10); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"UNKNOWN  TestUnknown", "UNKNOWN  TestNoElapsed", "0.000s  TestZero", "no test timing events"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q: %s", want, got)
		}
	}
	if strings.Count(got, "  TestA  ") != 2 || strings.Index(got, "TestA") > strings.Index(got, "TestB") {
		t.Fatal("repeated instances were lost or ties are nondeterministic:", got)
	}
	out.Reset()
	if err := r.print(&out, 1); err != nil || strings.Contains(out.String(), "TestB") {
		t.Fatal("report limit changed or escaped its per-package scope", err, out.String())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 0, nil }

func TestEventWriterRetainsRawBytesAndRejectsCorruptEvidence(t *testing.T) {
	e := testEvent{Package: "p", Test: "TestPassing", Action: "output", Output: "private passing chatter\n"}
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	var raw, output bytes.Buffer
	cancelled := false
	w := &eventWriter{log: &raw, output: &output, report: newTimings(), cancel: func() { cancelled = true }}
	for _, fragment := range [][]byte{data[:7], data[7:]} {
		if _, err := w.Write(fragment); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(raw.Bytes(), data) || output.Len() != 0 || cancelled || w.pending.Len() != 0 {
		t.Fatal("raw preservation or passing-output contract changed")
	}
	for _, tc := range []struct {
		name string
		log  io.Writer
		body []byte
	}{
		{"malformed", io.Discard, []byte("not-json\n")},
		{"oversize", io.Discard, append(bytes.Repeat([]byte("x"), maximumEventBytes), '\n')},
		{"log-failure", failWriter{}, data},
		{"short-log", shortWriter{}, data},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stopped := false
			w := &eventWriter{log: tc.log, output: io.Discard, report: newTimings(), cancel: func() { stopped = true }}
			if _, err := w.Write(tc.body); err == nil || w.err == nil || !stopped {
				t.Fatal("corrupt evidence did not stop its producer")
			}
		})
	}
	if err := newTimings().print(failWriter{}, 10); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("lost output error", err)
	}
}
