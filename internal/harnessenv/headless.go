// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/procinfo"
)

// Headless is a runtime launched without a durable interactive session.
const Headless = "headless"

// HeadlessPeer observes a local peer's own runtime and its potential hosts
// nearest first. The caller supplies the kernel-authenticated peer PID and
// the connection's captured incarnation, the bridge's start stamp, or both.
// No command arguments survive the observation.
func HeadlessPeer(
	ctx context.Context, peer int, connectedAt time.Time, stamp string,
) (runtime SessionProcess, ancestors []SessionProcess) {
	if peer <= 1 || (connectedAt.IsZero() && stamp == "") || !procinfo.Native {
		return runtime, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	p, err := processInventoryContext(ctx)
	if err != nil {
		return runtime, nil
	}
	row, ok := p.rows[peer]
	if !ok || (!connectedAt.IsZero() && !row.kernel.Start.Equal(connectedAt)) || (stamp != "" && row.start != stamp) {
		return runtime, nil
	}
	if live, err := p.present(peer); err != nil || !live {
		return runtime, nil
	}
	return p.headlessAncestry(peer)
}

func (p *processPass) headlessAncestry(pid int) (runtime SessionProcess, ancestors []SessionProcess) {
	for range 12 {
		row := p.rows[pid]
		parent := p.rows[row.parent]
		if parent.kernel.PID <= 1 || parent.kernel.PID == pid || parent.kernel.Start.After(row.kernel.Start) {
			break
		}
		pid = parent.kernel.PID
		path := p.path(pid)
		if path.state != processPresent {
			break
		}
		candidate := SessionProcess{PID: pid, Start: parent.kernel.Start.UnixMilli()}
		if runtime.PID != 0 {
			ancestors = append(ancestors, candidate)
			continue
		}
		name := filepath.Base(path.value)
		switch name {
		case "agy", "codex", "claude", "claude-code":
			if !p.headlessRuntime(pid, name) {
				return runtime, nil // the nearest runtime owns the bridge
			}
			runtime = candidate
		default:
			if Classify([]string{path.value}) != "" {
				return runtime, nil
			}
		}
	}
	return runtime, ancestors
}

func (p *processPass) headlessRuntime(pid int, name string) bool {
	args, err := procinfo.Command(pid)
	live, sameErr := p.present(pid)
	return err == nil && sameErr == nil && live && headlessInvocation(name, args)
}

func headlessInvocation(name string, argv []string) bool {
	if len(argv) < 2 {
		return false
	}
	args := argv[1:]
	if name != "codex" {
		if end := slices.Index(args, "--"); end >= 0 {
			args = args[:end]
		}
		return slices.Contains(args, "-p") || slices.Contains(args, "--print")
	}
	// Only the subcommand matters; `resume <thread> exec` passes a prompt to
	// the interactive CLI. Skip the known global options with operands.
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "-c", "--config", "-C", "--cd", "--enable", "--disable",
			"-s", "--sandbox", "-a", "--ask-for-approval", "-p", "--profile":
			i++
		default:
			if arg == "--" || !strings.HasPrefix(arg, "-") {
				return arg == "exec" || arg == "e"
			}
		}
	}
	return false
}
