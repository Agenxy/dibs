// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/agenxy/dibs/internal/procexec"
)

// exec's writer-copy goroutine, rather than a direct StdoutPipe read, lets the
// existing pipe-drain bound take effect even if a grandchild retains stdout.
func execute(ctx context.Context, argv []string, log *os.File, limit int, output, diagnostics io.Writer) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := newTimings()
	stream := &eventWriter{log: log, output: output, report: r, cancel: cancel}
	cmd := procexec.Command(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = stream, diagnostics
	runErr := cmd.Run()
	code := childExitCode(runErr)
	if stream.pending.Len() != 0 {
		stream.err = errors.Join(stream.err, errors.New("truncated go test JSON event"))
	}
	if code == 0 {
		stream.err = errors.Join(stream.err, r.checkSuccess())
	}
	if stream.err != nil && code == 0 {
		code = 1 // Telemetry corruption cannot turn a missing result into green.
	}
	var reportErr error
	if code != 0 {
		reportErr = errors.Join(copyFailedOutput(log, r, output), r.print(output, limit))
	}
	return code, errors.Join(runErr, stream.err, reportErr)
}

type eventWriter struct {
	log     io.Writer
	output  io.Writer
	report  *timings
	cancel  context.CancelFunc
	pending bytes.Buffer
	err     error
}

func (w *eventWriter) Write(body []byte) (int, error) {
	n, err := w.log.Write(body)
	if err == nil && n != len(body) {
		err = io.ErrShortWrite
	}
	if err == nil {
		_, err = w.pending.Write(body)
	}
	for err == nil {
		newline := bytes.IndexByte(w.pending.Bytes(), '\n')
		if newline < 0 {
			if w.pending.Len() > maximumEventBytes {
				err = errors.New("go test JSON event exceeds reader bound")
			}
			break
		}
		if newline >= maximumEventBytes {
			err = errors.New("go test JSON event exceeds reader bound")
			break
		}
		line := w.pending.Next(newline + 1)
		var event testEvent
		if err = json.Unmarshal(line, &event); err == nil {
			err = w.report.observe(event)
		}
		// Passing test chatter stays in the artifact, not the job log. Package
		// output stays visible, and failure output is copied after the run.
		if err == nil && event.Test == "" && event.Output != "PASS\n" {
			_, err = io.WriteString(w.output, event.Output)
		}
	}
	if err != nil {
		w.err = errors.Join(w.err, fmt.Errorf("read/write go test JSON: %w", err))
		w.cancel()
	}
	return n, err
}

func copyFailedOutput(log *os.File, r *timings, output io.Writer) error {
	if _, err := log.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return scanEvents(log, func(e testEvent) error {
		p := r.packages[e.Package]
		if e.Test == "" || p == nil || !p.failed || e.Output == "" {
			return nil // Package output was already streamed.
		}
		_, err := io.WriteString(output, e.Output)
		return err
	})
}

func childExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) && exited.ExitCode() > 0 {
		return exited.ExitCode()
	}
	return 1
}
