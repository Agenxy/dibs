// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procinfo"
)

// ChatGPTBridgeProcess observes the local stdio bridge itself. The shared
// app-server process cannot establish the life of an individual MCP bridge.
//
// ONLY A BRIDGE THE APP STARTED STANDS FOR THE THREAD. A shell tool in the
// thread can start `dibs mcp-stdio` too, and that bridge carries the thread's
// id (it inherits CODEX_THREAD_ID, and stampLocalBridgeSurface forwards it),
// so it is a fair witness of WHO is calling. It is no witness of how long the
// thread lives: it is a child of one command and exits with it, seconds later.
// Recording its PID handed the sweep a process that was already gone, and an
// idle agent was marked process_exited exactly one IdleTTL after its last
// call, with the app, its thread and its own native bridge all still running.
// The app's own bridges are children of the app-server and live as long as it
// does, so those are the only ones whose PID is evidence of the thread.
func ChatGPTBridgeProcess(peer int, start, thread string) (SessionProcess, bool) {
	if peer <= 1 || start == "" || !core.LooksLikeThreadID(thread) {
		return SessionProcess{}, false
	}
	bridge, err := procinfo.Inspect(peer)
	if err != nil || procinfo.Stamp(bridge.Start) != start {
		return SessionProcess{}, false
	}
	path, err := procinfo.Path(peer)
	if err != nil || filepath.Base(path) != "dibs" {
		return SessionProcess{}, false
	}
	args, err := procinfo.Command(peer)
	if err != nil || len(args) != 2 || args[1] != "mcp-stdio" || !appNativeBridge(bridge) {
		return SessionProcess{}, false
	}
	same, err := procinfo.SameProcess(bridge)
	if err != nil || !same {
		return SessionProcess{}, false
	}
	return SessionProcess{Session: thread, PID: peer, Start: bridge.Start.UnixMilli(), ChatGPTBridge: true}, true
}

// appNativeBridge reports whether the app-server itself started this bridge
// as an MCP server.
//
// THE DIRECT PARENT IS NOT ENOUGH. Codex starts a shell tool with setsid, and
// a shell given one command replaces itself with it, so `dibs mcp-stdio` run
// from a tool can sit directly under the app-server too. What a tool cannot
// share is the app-server's session: every tool launch gets a new one, while
// an MCP server is only put in a process group of its own and stays in the
// app-server's session (codex-rs spawn.rs detach_from_tty versus the stdio
// server launcher; measured 2026-11-30 on ChatGPT 0.158, where every app
// bridge reported the app-server's session). An unreadable session is no
// evidence.
func appNativeBridge(bridge procinfo.Process) bool {
	parent, path, ok := observedShellParent(bridge)
	if !ok || filepath.Base(path) != "codex" || !localAppServerProcess(parent, path) {
		return false
	}
	own, err := procinfo.SessionID(bridge.PID)
	if err != nil {
		return false
	}
	server, err := procinfo.SessionID(parent.PID)
	return err == nil && own == server && own != bridge.PID
}

// AppShellThreadOwner reports whether a bridge is reached from the local
// app-server through shell tooling alone. A descendant harness inherits
// CODEX_THREAD_ID too, so merely finding ChatGPT.app somewhere above it is
// insufficient. An unreadable hop cannot establish ownership.
func AppShellThreadOwner(pid int) bool {
	child, err := procinfo.Inspect(pid)
	if err != nil {
		return false
	}
	for range 6 {
		parent, path, ok := observedShellParent(child)
		if !ok {
			return false
		}
		name := filepath.Base(path)
		if name == "codex" {
			return localAppServerProcess(parent, path)
		}
		if !appShellTool(name) {
			return false
		}
		child = parent
	}
	return false
}

func observedShellParent(child procinfo.Process) (procinfo.Process, string, bool) {
	parent, err := procinfo.Inspect(child.PPID)
	if err != nil || parent.PID <= 1 || parent.Start.After(child.Start) {
		return procinfo.Process{}, "", false
	}
	path, err := procinfo.Path(parent.PID)
	if err != nil {
		return procinfo.Process{}, "", false
	}
	same, err := procinfo.SameProcess(parent)
	return parent, filepath.ToSlash(path), path != "" && same && err == nil
}

func appShellTool(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "python":
		return true
	}
	// Native Python paths can end in Python, python3, or python3.X.
	version, ok := strings.CutPrefix(name, "python")
	return ok && version != "" && strings.Trim(version, "0123456789.") == ""
}

func localAppServerProcess(row procinfo.Process, path string) bool {
	prefix, _, bundled := strings.Cut(path, "/ChatGPT.app/")
	if !bundled {
		return false
	}
	_, parentPath, ok := observedShellParent(row)
	if !ok || !strings.HasPrefix(parentPath, prefix+"/ChatGPT.app/") || filepath.Base(parentPath) == "codex" {
		return false
	}
	args, err := procinfo.Command(row.PID)
	if err != nil || len(args) == 0 || !appServerCommand(args[1:]) {
		return false
	}
	same, err := procinfo.SameProcess(row)
	return err == nil && same
}

func appServerCommand(args []string) bool {
	for len(args) > 0 {
		switch args[0] {
		case "app-server":
			return true
		case "-c", "--config", "--enable", "--disable":
			if len(args) < 2 {
				return false
			}
			args = args[2:]
		default:
			return false
		}
	}
	return false
}
