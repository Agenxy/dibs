// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

const maximumEventBytes = 8 << 20 // Same event bound as the existing CLI shard reader.

type testEvent struct {
	Time                        time.Time
	Action, Package, ImportPath string
	Test, Output                string
	Elapsed                     *float64
}

type timing struct {
	name     string
	started  time.Time
	status   string
	elapsed  float64
	finished bool
	known    bool
	ran      bool
}

type packageTimings struct {
	last    time.Time
	failed  bool
	started bool
	ended   bool
	current map[string]*timing
	all     []*timing
}

type timings struct{ packages map[string]*packageTimings }

func newTimings() *timings { return &timings{packages: map[string]*packageTimings{}} }

func (r *timings) observe(e testEvent) error {
	if e.Elapsed != nil && *e.Elapsed < 0 {
		return fmt.Errorf("negative go test elapsed time for %s/%s", e.Package, e.Test)
	}
	name := e.Package
	if name == "" {
		name = e.ImportPath // go test also emits build-output/build-fail records.
	}
	if name == "" {
		return nil
	}
	p := r.packages[name]
	if p == nil {
		p = &packageTimings{current: map[string]*timing{}}
		r.packages[name] = p
	}
	p.observe(e)
	return nil
}

func (p *packageTimings) observe(e testEvent) {
	if e.Time.After(p.last) {
		p.last = e.Time
	}
	switch e.Action {
	case "fail", "build-fail":
		p.failed = true
	case "start":
		p.started = true
	}
	if e.Test == "" {
		switch e.Action {
		case "pass", "fail", "skip":
			p.ended = true
		}
		return
	}
	p.started = true
	t := p.current[e.Test]
	if e.Action == "run" || t == nil {
		t = &timing{name: e.Test, status: "unfinished"}
		p.current[e.Test] = t
		p.all = append(p.all, t)
	}
	switch e.Action {
	case "run":
		t.started, t.ran = e.Time, true
	case "pass", "fail", "skip":
		t.status, t.finished = e.Action, true
		if e.Elapsed != nil {
			t.elapsed, t.known = *e.Elapsed, true
		}
	}
}

func (r *timings) checkSuccess() error {
	var ended bool
	for _, name := range slices.Sorted(maps.Keys(r.packages)) {
		p := r.packages[name]
		if p.failed {
			return fmt.Errorf("go test exited zero but reported failure in %s", name)
		}
		if p.started && !p.ended {
			return fmt.Errorf("go test exited zero without a package result for %s", name)
		}
		ended = ended || p.ended
		for _, t := range p.all {
			if t.ran && !t.finished {
				return fmt.Errorf("go test exited zero with an unfinished result for %s/%s", name, t.name)
			}
		}
	}
	if !ended {
		return fmt.Errorf("go test exited zero without any package results")
	}
	return nil
}

type rankedTiming struct {
	name, status string
	seconds      float64
	known        bool
}

func (p *packageTimings) ranked() []rankedTiming {
	rows := make([]rankedTiming, 0, len(p.all))
	for _, t := range p.all {
		row := rankedTiming{name: t.name, status: t.status, seconds: t.elapsed, known: t.known}
		if !t.finished && !t.started.IsZero() && !p.last.Before(t.started) {
			row.seconds, row.known = p.last.Sub(t.started).Seconds(), true
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b rankedTiming) int {
		if a.known != b.known {
			if a.known {
				return -1
			}
			return 1
		}
		if n := cmp.Compare(b.seconds, a.seconds); n != 0 {
			return n
		}
		return strings.Compare(a.name, b.name)
	})
	return rows
}

func (r *timings) print(w io.Writer, limit int) error {
	if _, err := fmt.Fprintln(w, "Slowest tests by package (Go elapsed; nested rows overlap):"); err != nil {
		return err
	}
	const unfinished = "Unfinished rows are wall-time lower bounds through the last observed package event."
	if _, err := fmt.Fprintln(w, unfinished); err != nil {
		return err
	}
	if len(r.packages) == 0 {
		_, err := fmt.Fprintln(w, "  no package timing events observed")
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(r.packages)) {
		if _, err := fmt.Fprintln(w, name+":"); err != nil {
			return err
		}
		rows := r.packages[name].ranked()
		if len(rows) == 0 {
			if _, err := fmt.Fprintln(w, "  no test timing events observed"); err != nil {
				return err
			}
		}
		for _, row := range rows[:min(limit, len(rows))] {
			elapsed := "UNKNOWN"
			if row.known {
				elapsed = fmt.Sprintf("%.3fs", row.seconds)
			}
			if _, err := fmt.Fprintf(w, "  %s  %s  [%s]\n", elapsed, row.name, row.status); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanEvents(reader io.Reader, consume func(testEvent) error) error {
	scan := bufio.NewScanner(reader)
	scan.Buffer(make([]byte, 4096), maximumEventBytes)
	for scan.Scan() {
		var event testEvent
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			return fmt.Errorf("invalid go test JSON: %w", err)
		}
		if err := consume(event); err != nil {
			return err
		}
	}
	return scan.Err()
}
