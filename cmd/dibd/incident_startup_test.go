// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

func TestProtectedStartupUsesDaemonEntryPoint(t *testing.T) {
	if os.Getenv("DIBS_TEST_INCIDENT_DAEMON") == "1" {
		os.Args = strings.Split(os.Getenv("DIBS_TEST_INCIDENT_ARGS"), "\n")
		flag.CommandLine = flag.NewFlagSet("dibd", flag.ContinueOnError)
		if err := run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !localtransport.Supported() {
		t.Skip("protected startup requires private Unix directory enforcement")
	}
	home := privateDaemonFixtureDir(t)
	dir := privateDaemonFixtureDir(t)
	for range 2 {
		bootIncidentFixture(t, home, dir, "", "-require-incident-floor")
		bootIncidentFixture(t, home, dir, "", "-check", "-require-incident-floor")
	}
	bootIncidentFixture(t, home, dir, "requires -require-incident-floor")
	bootIncidentFixture(t, privateDaemonFixtureDir(t), dir, "no outside incident record", "-require-incident-floor")
	bootIncidentFixture(t, home, dir, "flag provided but not defined", "-require-incident-floor", "-never-reset")

	legacy := privateDaemonFixtureDir(t)
	for range 2 {
		bootIncidentFixture(t, home, legacy, "")
		bootIncidentFixture(t, home, legacy, "", "-check")
	}
	bootIncidentFixture(t, home, legacy, "no outside incident record", "-require-incident-floor")
}

func bootIncidentFixture(t *testing.T, home, dir, refusal string, extra ...string) {
	t.Helper()
	bootIncidentMachine(t, home, dir, "incident-daemon-test", refusal, extra...)
}

func bootIncidentMachine(t *testing.T, home, dir, machine, refusal string, extra ...string) {
	t.Helper()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestProtectedStartupUsesDaemonEntryPoint$")
	args := append([]string{"dibd", "-dir", dir, "-addr", port.Addr, "-allow-parallel"}, extra...)
	cmd.Env = append(nativeProbeEnv(home, "", ""), "DIBS_NOTIFY=off", "GORACE=atexit_sleep_ms=0",
		"DIBS_MACHINE_ID="+machine, "DIBS_TEST_INCIDENT_DAEMON=1",
		"DIBS_TEST_INCIDENT_ARGS="+strings.Join(args, "\n"))
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	port.Release(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	scanner := bufio.NewScanner(pipe)
	listened := false
	for scanner.Scan() {
		line := scanner.Text()
		output.WriteString(line + "\n")
		if strings.Contains(line, "dibd up") {
			listened = true
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				cancel()
			}
			break
		}
	}
	err = cmd.Wait()
	if refusal != "" {
		if listened || err == nil || !strings.Contains(output.String(), refusal) {
			t.Fatalf("want %q before listening: %v\n%s", refusal, err, output.String())
		}
		return
	}
	if !listened && (err != nil || !strings.Contains(output.String(), "replays")) {
		t.Fatalf("startup or preflight failed: %v\n%s", err, output.String())
	}
}
