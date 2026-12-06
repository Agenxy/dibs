// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOrderlyShutdownLogsReceivedSignal(t *testing.T) {
	const version = "0.0.20"
	bin := qBuildCLI(t)
	t.Run("dibs stop", func(t *testing.T) {
		dir := privateDaemonFixtureDir(t)
		// Both processes need the same isolated registry. The CLI's own success
		// message proves it found this test daemon and waited for its exit.
		env := nativeProbeEnv(t.TempDir(), "", "")
		addr, stop, logs := qStartBoardCaptured(t, dir, append(env, "DIBS_TEST_DAEMON_BUILD="+version)...)
		out, err := qClientEnv(t, bin, dir, addr, "", env, "stop")
		if err != nil || !strings.Contains(string(out), "stopped dibd (pid ") {
			t.Fatalf("dibs stop did not stop the test daemon: %v %s", err, out)
		}
		stop()
		assertShutdownLog(t, logs(), syscall.SIGTERM.String(), version, true)
	})
	t.Run("interrupt", func(t *testing.T) {
		_, interrupt, logs := qStartBoardCaptured(t, privateDaemonFixtureDir(t), "DIBS_TEST_DAEMON_BUILD="+version)
		interrupt()
		assertShutdownLog(t, logs(), os.Interrupt.String(), version, false)
	})
}

func assertShutdownLog(t *testing.T, logs, signal, version string, cli bool) {
	t.Helper()
	var count int
	for line := range strings.SplitSeq(logs, "\n") {
		if !strings.Contains(line, `msg="dibd stopping"`) {
			continue
		}
		count++
		if !strings.Contains(line, "level=INFO ") || !strings.Contains(line, "signal="+signal+" ") ||
			!strings.Contains(line, "version="+version+" ") {
			t.Fatalf("shutdown line omitted its level, signal or version: %s", line)
		}
		if requested := strings.Contains(line, ` requested_by="dibs stop" `); requested != cli {
			t.Errorf("shutdown line misstates the explicit stop request: %s", line)
		}
		_, uptime, ok := strings.Cut(line, " uptime=")
		d, err := time.ParseDuration(uptime)
		if !ok || err != nil || d <= 0 {
			t.Fatalf("shutdown line omitted elapsed uptime: %s", line)
		}
	}
	if count != 1 {
		t.Fatalf("expected one orderly shutdown line, got %d:\n%s", count, logs)
	}
}
