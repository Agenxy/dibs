// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

type testEvent struct {
	Action, Test, Output string
	Elapsed              float64
}

type observation struct{ Runs, Finished int }

type suite struct {
	Binary, Dir, Package, Converter string
	Names                           []string
}

type runOptions struct {
	Root    string
	Env     []string
	Timeout time.Duration
	Weights map[string]float64
	Shards  int
	Output  io.Writer
}

type shardResult struct {
	Observed map[string]observation
	Failed   []string
	Err      error
	Tail     string
	LogName  string
	Duration time.Duration
}

type lockedOutput struct {
	mu  sync.Mutex
	w   io.Writer
	err error
}

func (w *lockedOutput) printf(format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		w.mu.Lock()
		w.err = errors.Join(w.err, err)
		w.mu.Unlock()
	}
}

func (w *lockedOutput) failure() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *lockedOutput) Write(body []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(body)
}

func runSuite(ctx context.Context, target suite, opts runOptions) error {
	plan, err := makePlan(target.Names, opts.Weights, opts.Shards)
	if err != nil {
		return err
	}
	output := &lockedOutput{w: opts.Output}
	results := make([]shardResult, len(plan))
	var workers sync.WaitGroup
	for i, part := range plan {
		workers.Go(func() {
			results[i] = runShard(ctx, target, opts, i, part)
			results[i].Err = checkedShardError(part.Names, results[i])
			output.printf("CLI shard %d: %d assigned, %.3fs, error=%v\n",
				i+1, len(part.Names), results[i].Duration.Seconds(), results[i].Err)
		})
	}
	workers.Wait()
	var failures []error
	for i, result := range results {
		if err := result.Err; err != nil {
			if reportErr := printFailedTests(output, i+1, opts.Root, result.LogName, result.Failed); reportErr != nil {
				err = errors.Join(err, fmt.Errorf("report failing tests: %w", reportErr))
			}
			output.printf("CLI shard %d last output:\n%s\n", i+1, result.Tail)
			failures = append(failures, fmt.Errorf("CLI shard %d: %w", i+1, err))
		}
	}
	return errors.Join(append(failures, output.failure())...)
}

func checkedShardError(expected []string, result shardResult) error {
	var testErr error
	if len(result.Failed) != 0 {
		testErr = fmt.Errorf("failing tests: %s", strings.Join(result.Failed, ", "))
	}
	return errors.Join(result.Err, checkObserved(expected, result.Observed), testErr)
}

func runShard(parent context.Context, target suite, opts runOptions, index int, part shard) (result shardResult) {
	started := time.Now()
	defer func() { result.Duration = time.Since(started) }()
	result.Observed = map[string]observation{}
	if len(part.Names) == 0 && (len(target.Names) != 0 || index > 0) {
		return result
	}
	root, err := os.OpenRoot(opts.Root)
	if err != nil {
		result.Err = err
		return result
	}
	defer func() { result.Err = errors.Join(result.Err, root.Close()) }()
	name := fmt.Sprintf("shard-%d", index+1)
	dir := filepath.Join(opts.Root, name)
	if err := root.Mkdir(name, 0o700); err != nil {
		result.Err = err
		return result
	}
	log, err := root.OpenFile(name+".jsonl", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		result.Err = err
		return result
	}
	defer func() { result.Err = errors.Join(result.Err, log.Close()) }()
	ctx, cancel := context.WithTimeout(parent, opts.Timeout)
	defer cancel()
	pipeline, err := startPipeline(ctx, target, opts, dir, part.Names)
	if err != nil {
		result.Err = err
		return result
	}
	defer func() { _ = pipeline.output.Close() }()
	result = readEvents(ctx, pipeline.output, log)
	result.LogName = name + ".jsonl"
	if result.Err != nil {
		cancel() // malformed/truncated output cannot leave a writer blocked
	}
	result.Err = errors.Join(result.Err, <-pipeline.ended, pipeline.converter.Wait())
	if pipeline.diagnostics.Len() != 0 {
		result.Err = errors.Join(result.Err, fmt.Errorf("test2json: %s", &pipeline.diagnostics))
	}
	return result
}

// Read the private artifact after the shard exits so passing tests do not
// require in-memory output buffers. Each block includes descendant test events
// in their original order, including output emitted during cleanup.
func printFailedTests(output *lockedOutput, shard int, dir, logName string, failed []string) error {
	var log *os.File
	for _, name := range failed {
		if name == "<package>" {
			continue // Unattributed output remains in the shard tail.
		}
		if log == nil {
			root, err := os.OpenRoot(dir)
			if err != nil {
				return err
			}
			defer func() { _ = root.Close() }()
			log, err = root.Open(logName)
			if err != nil {
				return err
			}
			defer func() { _ = log.Close() }()
		}
		if _, err := log.Seek(0, io.SeekStart); err != nil {
			return err
		}
		output.printf("CLI shard %d failing test %s:\n", shard, name)
		if err := copyTestOutput(output, log, name); err != nil {
			return err
		}
		output.printf("\n")
	}
	return nil
}

func copyTestOutput(output io.Writer, log io.Reader, name string) error {
	scan := bufio.NewScanner(log)
	scan.Buffer(make([]byte, 4096), 8<<20)
	branch := name + "/"
	for scan.Scan() {
		var event testEvent
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			return err
		}
		if event.Output != "" && (event.Test == name || strings.HasPrefix(event.Test, branch)) {
			if _, err := io.WriteString(output, event.Output); err != nil {
				return err
			}
		}
	}
	return scan.Err()
}

type shardPipeline struct {
	converter   *exec.Cmd
	output      io.ReadCloser
	ended       chan error
	diagnostics bytes.Buffer
}

func startPipeline(
	ctx context.Context, target suite, opts runOptions, dir string, names []string,
) (*shardPipeline, error) {
	pipeline := &shardPipeline{ended: make(chan error, 1)}
	converter := procexec.Command(ctx, target.Converter, "-t", "-p", target.Package)
	pipeline.converter = converter
	converter.Stderr = &pipeline.diagnostics
	input, err := converter.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := converter.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	pipeline.output = output
	if err := converter.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		return nil, err
	}
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	pattern := "^(" + strings.Join(quoted, "|") + ")$"
	if len(names) == 0 {
		pattern = "^$"
	}
	command := procexec.Command(ctx, target.Binary, "-test.v=test2json", "-test.run="+pattern,
		"-test.count=1", "-test.parallel=1", "-test.timeout="+opts.Timeout.String())
	command.Dir = target.Dir
	command.Env = append(append([]string(nil), opts.Env...), "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir, "DIBS_NOTIFY=off")
	// Not *os.File: exec owns a bounded copier. A grandchild retaining stdout
	// must produce ErrWaitDelay, not keep test2json (and the gate) alive forever.
	writer := &struct{ io.Writer }{input}
	command.Stdout, command.Stderr = writer, writer
	if err := command.Start(); err != nil {
		_ = input.Close()
		_ = converter.Wait()
		_ = output.Close()
		return nil, err
	}
	go func() { pipeline.ended <- command.Wait(); _ = input.Close() }()
	return pipeline, nil
}

func readEvents(ctx context.Context, output io.ReadCloser, log io.Writer) (result shardResult) {
	result.Observed = map[string]observation{}
	readDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = output.Close()
		case <-readDone:
		}
	}()
	scan := bufio.NewScanner(output)
	scan.Buffer(make([]byte, 4096), 8<<20)
	for scan.Scan() {
		line := scan.Bytes()
		_, writeErr := log.Write(append(append([]byte(nil), line...), '\n'))
		var event testEvent
		decodeErr := json.Unmarshal(line, &event)
		if writeErr != nil || decodeErr != nil {
			result.Err = errors.Join(result.Err, writeErr, decodeErr)
		}
		if decodeErr == nil {
			noteEvent(result.Observed, event)
			if event.Action == "fail" {
				name := event.Test
				if name == "" {
					name = "<package>"
				}
				result.Failed = append(result.Failed, name)
			}
			result.Tail += event.Output
			if len(result.Tail) > 8192 {
				result.Tail = result.Tail[len(result.Tail)-8192:]
			}
		}
	}
	close(readDone)
	result.Err = errors.Join(result.Err, scan.Err())
	return result
}

func checkObserved(expected []string, observed map[string]observation) error {
	remaining := make(map[string]observation, len(observed))
	for name, counts := range observed {
		remaining[name] = counts
	}
	var failures []error
	for _, name := range expected {
		counts := remaining[name]
		if counts.Runs != 1 || counts.Finished != 1 {
			failures = append(failures, fmt.Errorf("%s ran %d times and completed %d times; want exactly once",
				name, counts.Runs, counts.Finished))
		}
		delete(remaining, name)
	}
	if len(remaining) != 0 {
		failures = append(failures, fmt.Errorf("unassigned tests ran: %v", remaining))
	}
	return errors.Join(failures...)
}

func noteEvent(observed map[string]observation, event testEvent) {
	if event.Test == "" || strings.Contains(event.Test, "/") {
		return
	}
	current := observed[event.Test]
	switch event.Action {
	case "run":
		current.Runs++
	case "pass", "fail", "skip":
		current.Finished++
	}
	observed[event.Test] = current
}
