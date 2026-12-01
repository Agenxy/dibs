// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"syscall"

	"github.com/agenxy/dibs/internal/procexec"
)

// --child starts the rest of argv as an ordinary child, the way Codex starts
// an MCP server. --tool-child starts it in a new session, the way Codex starts
// a shell tool (setsid), which covers a shell that replaced itself with the
// command it was given.
func main() {
	i, tool := slices.Index(os.Args, "--child"), false
	if j := slices.Index(os.Args, "--tool-child"); j >= 0 && (i < 0 || j < i) {
		i, tool = j, true
	}
	if i >= 0 && i+1 < len(os.Args) {
		args := os.Args[i+1:]
		child := procexec.Command(context.Background(), args[0], args[1:]...)
		child.SysProcAttr = &syscall.SysProcAttr{Setsid: tool}
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := child.Run(); err != nil {
			panic(err)
		}
		return
	}
	fmt.Printf("%d %t\n", os.Getpid(), os.Getenv("CODEX_THREAD_ID") == "test-shell-thread")
	_, _ = io.Copy(io.Discard, os.Stdin)
}
