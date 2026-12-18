// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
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
	if len(os.Args) == 3 && os.Args[1] == "--rpc" {
		serveFixtureRPC(os.Args[2])
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func serveFixtureRPC(dir string) {
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil), Timeout: 5 * time.Second}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://localhost", bytes.NewReader(scanner.Bytes()))
		if err != nil {
			panic(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		resp, err := client.Do(req)
		if err != nil {
			reportFixtureRPCError(err)
			return
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			reportFixtureRPCError(err)
			return
		}
		fmt.Println(string(bytes.TrimSpace(body)))
	}
	if err := scanner.Err(); err != nil {
		panic(err)
	}
}

func reportFixtureRPCError(err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		fmt.Println("DIBS_FIXTURE_RPC_DEADLINE")
		return
	}
	panic(err)
}
