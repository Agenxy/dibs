// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"context"
	"errors"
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
// No command arguments survive the observation. Unavailable evidence is an
// error, never a negative headless result. A runtime already identified as
// headless survives a later error while observing its potential hosts.
func HeadlessPeer(
	ctx context.Context, peer int, connectedAt time.Time, stamp string,
) (runtime SessionProcess, ancestors []SessionProcess, err error) {
	if peer <= 1 || (connectedAt.IsZero() && stamp == "") || !procinfo.Native {
		return runtime, nil, errors.New("headless peer lacks native incarnation evidence")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	p, err := processInventoryContext(ctx)
	if err != nil {
		return runtime, nil, err
	}
	row, ok := p.rows[peer]
	if !ok || (!connectedAt.IsZero() && !row.kernel.Start.Equal(connectedAt)) || (stamp != "" && row.start != stamp) {
		return runtime, nil, errors.New("headless peer incarnation does not match inventory")
	}
	if live, err := p.present(peer); err != nil || !live {
		return runtime, nil, errors.Join(err, errors.New("headless peer incarnation is unavailable"))
	}
	return p.headlessAncestry(peer)
}

// errHeadlessAncestorDepth reports a walk that stopped at its bound with
// ancestors left unread. A runtime found below the bound is still returned.
var errHeadlessAncestorDepth = errors.New("headless ancestor depth limit reached")

func (p *processPass) headlessAncestry(pid int) (runtime SessionProcess, ancestors []SessionProcess, err error) {
	for range 12 {
		parent, err := p.headlessParent(pid)
		if err != nil || parent.PID <= 1 {
			return runtime, ancestors, err
		}
		pid = parent.PID
		path := p.path(pid)
		if path.state != processPresent {
			return runtime, ancestors, errors.Join(path.err, errors.New("headless ancestor executable is unavailable"))
		}
		candidate := SessionProcess{PID: pid, Start: parent.Start.UnixMilli()}
		if runtime.PID != 0 {
			ancestors = append(ancestors, candidate)
			continue
		}
		name := filepath.Base(path.value)
		switch name {
		case "agy", "codex", "claude", "claude-code":
			headless, err := p.headlessRuntime(pid, name)
			if err != nil || !headless {
				return runtime, nil, err // the nearest runtime owns the bridge
			}
			runtime = candidate
		default:
			if Classify([]string{path.value}) != "" {
				return runtime, nil, nil
			}
		}
	}
	return runtime, ancestors, errHeadlessAncestorDepth
}

func (p *processPass) headlessParent(pid int) (procinfo.Process, error) {
	if err := p.ctx.Err(); err != nil {
		return procinfo.Process{}, err
	}
	row := p.rows[pid]
	if row.parent <= 1 {
		return procinfo.Process{}, nil
	}
	parent, ok := p.rows[row.parent]
	if !ok || parent.kernel.PID == pid || parent.kernel.Start.After(row.kernel.Start) {
		return procinfo.Process{}, errors.New("headless ancestor incarnation is unavailable")
	}
	return parent.kernel, nil
}

func (p *processPass) headlessRuntime(pid int, name string) (bool, error) {
	args, err := procinfo.Command(pid)
	live, sameErr := p.present(pid)
	if err != nil || sameErr != nil || !live {
		return false, errors.Join(err, sameErr, errors.New("headless runtime arguments are unavailable"))
	}
	return headlessInvocation(name, args), nil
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
