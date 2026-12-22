// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package harnessenv

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/agenxy/dibs/internal/procinfo"
)

func TestHeadlessInventoryUnknownIsNotANegative(t *testing.T) {
	bridge, _ := nativeAppProcesses(t)
	previous := appProcessPass
	t.Cleanup(func() { appProcessPass = previous })
	for _, unavailable := range []error{context.DeadlineExceeded, os.ErrPermission} {
		appProcessPass = func(context.Context) (*processPass, error) { return nil, unavailable }
		runtime, ancestors, err := HeadlessPeer(t.Context(), bridge.PID, bridge.Start, "")
		if runtime.PID != 0 || len(ancestors) != 0 || !errors.Is(err, unavailable) {
			t.Fatalf("unavailable inventory became a negative headless result: %+v %v %v", runtime, ancestors, err)
		}
	}
}

func TestPositiveHeadlessRuntimeSurvivesUnknownHostAncestry(t *testing.T) {
	bridge, parent := nativeAppProcessesWithArgs(t, "codex", []string{"exec"})
	runtime, _, err := HeadlessPeer(t.Context(), bridge.PID, bridge.Start, "")
	// A process tree deeper than the walk's bound (the release preflight runs
	// tests several wrappers down) ends the ancestor walk early. That says
	// nothing about the runtime, which is what this setup step establishes.
	if (err != nil && !errors.Is(err, errHeadlessAncestorDepth)) ||
		runtime.PID != parent.PID || runtime.Start != parent.Start.UnixMilli() {
		t.Fatalf("setup: real headless runtime not observed: %+v / %v", runtime, err)
	}
	previousPath, previousFallback := nativeProcessPath, processPathFallback
	t.Cleanup(func() { nativeProcessPath, processPathFallback = previousPath, previousFallback })
	nativeProcessPath = func(pid int) (string, error) {
		if pid == parent.PPID {
			return "", os.ErrPermission
		}
		return previousPath(pid)
	}
	processPathFallback = func(ctx context.Context, pid int) (string, error) {
		if pid == parent.PPID {
			return "", os.ErrPermission
		}
		return previousFallback(ctx, pid)
	}
	runtime, ancestors, err := HeadlessPeer(t.Context(), bridge.PID, bridge.Start, procinfo.Stamp(bridge.Start))
	if !errors.Is(err, os.ErrPermission) || runtime.PID != parent.PID || len(ancestors) != 0 {
		t.Fatalf("denied host ancestry erased positive headless evidence: %+v %v / %v", runtime, ancestors, err)
	}
}
