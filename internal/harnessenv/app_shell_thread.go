// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procinfo"
)

// ChatGPTBridgeProcess identifies the process whose life is the thread's life:
// the local app-server that owns the calling bridge, not the bridge itself.
//
// THE BRIDGE PID WAS THE WRONG NOUN, TWICE. Recording the calling bridge's PID
// (#696) let a short-lived `dibs mcp-stdio` that a shell tool started stand
// for the thread: it inherits CODEX_THREAD_ID, and it exits with its command,
// so the sweep found the PID gone and marked an idle agent process_exited one
// IdleTTL after its last call. Narrowing that to the app's own bridges (#697)
// was correct and not sufficient: an agent that reaches Dibs only through
// shell-started bridges and hooks never made a call that qualified, so its
// dead PID was never corrected and it kept flapping. Measured 2026-11-30:
// gpt-agenxy-procurement, swept at 22:13:40, 45 minutes after its last call,
// with no refresh since the install.
//
// Every bridge that may speak for a thread, native or shell-started, is
// reached from one app-server (AppShellThreadOwner), and that app-server lives
// exactly as long as the app. So it is the process recorded: any verified call
// keeps the row pointing at it, a call through a short-lived bridge records
// nothing short-lived, and quitting the app is still an exit. Several agents
// share it, which is the truth: their threads live in one process.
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
	if err != nil || len(args) != 2 || args[1] != "mcp-stdio" {
		return SessionProcess{}, false
	}
	if same, err := procinfo.SameProcess(bridge); err != nil || !same {
		return SessionProcess{}, false
	}
	server, ok := appServerOwner(bridge)
	if !ok {
		return SessionProcess{}, false
	}
	return SessionProcess{Session: thread, PID: server.PID, Start: server.Start.UnixMilli(), ChatGPTBridge: true}, true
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
	_, ok := appServerOwner(child)
	return ok
}

// appServerOwner walks from a process through shell tooling alone to the
// local app-server, and returns that app-server.
func appServerOwner(child procinfo.Process) (procinfo.Process, bool) {
	for range 6 {
		parent, path, ok := observedShellParent(child)
		if !ok {
			return procinfo.Process{}, false
		}
		name := filepath.Base(path)
		if name == "codex" {
			return parent, localAppServerProcess(parent, path)
		}
		if !appShellTool(name) {
			return procinfo.Process{}, false
		}
		child = parent
	}
	return procinfo.Process{}, false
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
