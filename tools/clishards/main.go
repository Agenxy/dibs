// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Clishards runs the complete CLI race suite in three isolated processes.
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
	"time"

	"github.com/agenxy/dibs/internal/testexec"
)

const shardDeadline = 15 * time.Minute

func main() {
	os.Exit(mainCode())
}

func mainCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return exitCode(err)
}

func run(ctx context.Context, args []string, output, diagnostics io.Writer) error {
	flags := flag.NewFlagSet("clishards", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	stamp := flags.String("stamp", "", "CLI fixture linker version (release gate uses 0.0.10)")
	others := flags.Bool("others", false, "run every other package under the ordinary race gate")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v; run clishards -help", flags.Args())
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("go is unavailable; use mise exec -- go run ./tools/clishards: %w", err)
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if *others {
		if *stamp != "" {
			return fmt.Errorf("-others cannot be combined with a CLI version stamp")
		}
		return runOtherPackages(ctx, goTool, dir, output)
	}
	return runCLIShards(ctx, goTool, dir, *stamp, output)
}

func runCLIShards(ctx context.Context, goTool, dir, stamp string, writer io.Writer) (err error) {
	output := &lockedOutput{w: writer}
	scratch, err := testexec.NewScratch(testexec.ShortTempBase())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, scratch.Close()) }()
	root := scratch.Dir
	started := time.Now()
	target, err := prepareSuite(ctx, goTool, dir, "./cmd/dibs", root, stamp)
	if err == nil {
		output.printf("CLI inventory: %d top-level tests/examples/fuzz targets; 3 processes, 15m each, parallel=1\n",
			len(target.Names))
		if err = output.failure(); err == nil {
			err = runSuite(ctx, target, runOptions{
				Root: root, Env: os.Environ(), Timeout: shardDeadline,
				Weights: recordedWeights, Shards: 3, Output: output,
			})
		}
	}
	output.printf("CLI shards wall time including one compile: %.3fs\n", time.Since(started).Seconds())
	return errors.Join(err, output.failure())
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) && exited.ExitCode() > 0 {
		return exited.ExitCode()
	}
	return 1
}
