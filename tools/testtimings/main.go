// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Testtimings adds durable JSON timing evidence without changing go test's gate.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
)

func main() {
	os.Exit(entry())
}

func entry() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return mainCode(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

func mainCode(ctx context.Context, args []string, output, diagnostics io.Writer) int {
	flags := flag.NewFlagSet("testtimings", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	logName := flags.String("json-out", "", "fresh private JSON artifact path (required when running tests)")
	reportName := flags.String("report", "", "report an existing JSON artifact without running tests")
	limit := flags.Int("limit", 10, "slowest tests per package (1–100; nested times are not additive)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *limit < 1 || *limit > 100 {
		_, _ = fmt.Fprintln(diagnostics, "testtimings: choose -limit between 1 and 100")
		return 2
	}
	if *reportName != "" {
		if *logName != "" || flags.NArg() != 0 {
			_, _ = fmt.Fprintln(diagnostics, "testtimings: -report accepts no test command or -json-out")
			return 2
		}
		return reportFile(*reportName, *limit, output, diagnostics)
	}
	if *logName == "" || flags.NArg() == 0 {
		_, _ = fmt.Fprintln(diagnostics, "testtimings: use -json-out <fresh-path> -- <go test flags and packages>")
		return 2
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, "testtimings: Go unavailable; run through mise exec:", err)
		return 1
	}
	log, err := os.OpenFile(*logName, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, "testtimings: choose a fresh -json-out path:", err)
		return 1
	}
	code, err := execute(ctx, append([]string{goTool, "test", "-json"}, flags.Args()...), log, *limit, output, diagnostics)
	if closeErr := log.Close(); closeErr != nil {
		err = errors.Join(err, closeErr)
		if code == 0 {
			code = 1
		}
	}
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, "testtimings:", err)
	}
	return code
}

func reportFile(name string, limit int, output, diagnostics io.Writer) int {
	f, err := os.Open(filepath.Clean(name))
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, "testtimings: open report:", err)
		return 1
	}
	r := newTimings()
	err = scanEvents(f, r.observe)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = r.print(output, limit)
	}
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, "testtimings: read report:", err)
		return 1
	}
	return 0
}
