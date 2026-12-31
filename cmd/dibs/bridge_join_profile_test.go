// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestRunningStdioBridgeFollowsJoinedProfileInPlace(t *testing.T) {
	dir := cliIPCProfile(t)
	const secret = "local-fixture-only"
	var localCalls, remoteCalls atomic.Int32
	local := newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !bridgeJoinToolCall(w, r) {
			return
		}
		localCalls.Add(1)
		if r.Header.Get("X-Dibs-Local") != secret || r.Header.Get(hostauth.Header) != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeBridgeJoinReply(w, "local")
	}))
	writeJoinFixture(t, filepath.Join(dir, "dibs.toml"), "addr = "+strconv.Quote(strings.TrimPrefix(local.URL, "http://"))+"\n")
	writeJoinFixture(t, filepath.Join(dir, "local.secret"), secret)

	key, _, err := hostauth.New()
	if err != nil {
		t.Fatal(err)
	}
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !bridgeJoinToolCall(w, r) {
			return
		}
		remoteCalls.Add(1)
		if r.TLS == nil || r.Header.Get(hostauth.Header) != key || r.Header.Get("X-Dibs-Local") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeBridgeJoinReply(w, "joined")
	}))
	t.Cleanup(hub.Close)
	stage := t.TempDir()
	authority := strings.TrimPrefix(hub.URL, "https://")
	writeJoinFixture(t, filepath.Join(stage, "dibs.toml"), "addr = "+strconv.Quote(authority)+"\nclient_transport = \"https\"\n")
	writeJoinFixture(t, filepath.Join(stage, joinedHostMode), "joined-host\n")
	writeJoinFixture(t, filepath.Join(stage, hostauth.File), key)
	trustDiagnosticServer(t, stage, hub)

	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestIdentityRecoveryBridgeProcess$")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "USERPROFILE=" + dir,
		"TMPDIR=" + os.TempDir(), "TEMP=" + os.TempDir(), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
		cliFixtureRootEnv + "=" + serviceFixtureRoot,
		"DIBS_DIR=" + dir, "DIBS_NOTIFY=off", "DIBS_TEST_IDENTITY_RECOVERY_BRIDGE=1",
		"DIBS_ADDR=" + local.URL, clientTransportEnv + "=local",
	}
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	reader := bufio.NewReader(out)
	call := func() map[string]any {
		t.Helper()
		if _, err := fmt.Fprintln(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"board"}}`); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		var got map[string]any
		go func() {
			line, err := reader.ReadBytes('\n')
			if err == nil {
				err = json.Unmarshal(line, &got)
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("running bridge did not reply")
		}
		return got
	}
	assertBoard := func(reply map[string]any, want string) {
		t.Helper()
		result, _ := reply["result"].(map[string]any)
		if result["board"] != want {
			t.Fatalf("bridge did not reach %s profile: %v", want, reply)
		}
	}
	assertBoard(call(), "local")
	before := localCalls.Load()
	if before == 0 || remoteCalls.Load() != 0 {
		t.Fatal("fixture did not start on the local profile")
	}
	writeJoinFixture(t, filepath.Join(dir, joinedHostMode), "joined-host\n")
	if reply := call(); reply["error"] == nil || localCalls.Load() != before || remoteCalls.Load() != 0 {
		t.Fatalf("bridge sent during partially published join: %v", reply)
	}
	if err := moveJoinedFiles(stage, dir, authority); err != nil {
		t.Fatal(err)
	}
	assertBoard(call(), "joined")
	if localCalls.Load() != before || remoteCalls.Load() == 0 {
		t.Fatal("joined request did not go exclusively to the verified hub")
	}
}

// Startup metadata completions can run in parallel. Only count the requests
// sent over the stdio pipe as evidence of the profile transition.
func bridgeJoinToolCall(w http.ResponseWriter, r *http.Request) bool {
	var call struct {
		Method string `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	if call.Method != "tools/call" {
		w.WriteHeader(http.StatusAccepted)
		return false
	}
	return true
}

func writeBridgeJoinReply(w http.ResponseWriter, board string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"board":%q}}`, board)
}
