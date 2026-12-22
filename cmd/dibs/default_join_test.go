// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

func defaultJoinBinaries(t *testing.T) string {
	t.Helper()
	bins := t.TempDir()
	buildCLIFixture(t, filepath.Join(bins, "dibs"), ".")
	buildCLIFixture(t, filepath.Join(bins, "dibd"), "../dibd")
	return bins
}

func TestDefaultJoinCLI(t *testing.T) {
	t.Parallel() // each command and daemon uses its own profile, ports and env
	bins := defaultJoinBinaries(t)
	t.Run("running daemon", func(t *testing.T) {
		f := newDefaultJoinFixture(t, bins)
		f.startLocal(t)
		out, err := f.join("")
		if err == nil || !strings.Contains(out, "dibs stop") {
			t.Fatalf("want live-daemon refusal and stop hint: %v\n%s", err, out)
		}
	})
	t.Run("stopped board", func(t *testing.T) {
		f := newDefaultJoinFixture(t, bins)
		writeJoinFixture(t, filepath.Join(f.dir, "ledger.jsonl"), "keep this ledger\n")
		out, err := f.join("")
		if err == nil || !strings.Contains(out, "move") || !strings.Contains(out, "ledger") {
			t.Fatalf("want ledger refusal and move-aside hint: %v\n%s", err, out)
		}
		if got, _ := os.ReadFile(filepath.Join(f.dir, "ledger.jsonl")); string(got) != "keep this ledger\n" {
			t.Fatalf("ledger changed: %q", got)
		}
	})
	t.Run("join and rollback", func(t *testing.T) {
		f := newDefaultJoinFixture(t, bins)
		seedFencedJoinLedger(t, f.backup)
		const scopedCache = `{"custody-session:v1:fixture":"fixture-hub","credential:v1:fixture":"synthetic-private-recovery"}`
		writeJoinFixture(t, filepath.Join(f.backup, scopedNonceStore), scopedCache)
		oldLedgerPath := filepath.Join(f.backup, "ledger.jsonl")
		oldLedger, err := os.ReadFile(oldLedgerPath)
		if err != nil {
			t.Fatal(err)
		}
		out, err := f.join("")
		if err != nil || !strings.Contains(out, "dibs host add") || !strings.Contains(out, "existing-host-id") {
			t.Fatalf("want enrollment for existing identity: %v\n%s", err, out)
		}
		if _, err := os.Stat(filepath.Join(f.dir, "host.auth")); !os.IsNotExist(err) {
			t.Fatal("planning published a profile")
		}
		assertNoJoinFence(t, f.backup)
		out, err = f.join(f.key)
		if err != nil || strings.Contains(out, f.key) {
			t.Fatalf("join failed or leaked credential: %v", err)
		}
		if data, err := localtransport.ReadPrivateSingleFile(filepath.Join(f.dir, scopedNonceStore)); err != nil ||
			string(data) != scopedCache || strings.Contains(out, "synthetic-private-recovery") {
			t.Fatal("default join did not carry the scoped cache privately")
		}
		assertNoJoinFence(t, f.dir)
		out, err = f.cli("", "doctor")
		for _, want := range []string{"joined host credential accepted over HTTPS", "ledger lives on the daemon"} {
			if err != nil || !strings.Contains(out, want) {
				t.Fatalf("doctor: %v\n%s", err, out)
			}
		}
		args := []string{"-dir", f.dir}
		if runtime.GOOS == "darwin" {
			args = []string{"-app-service"}
		}
		cmd := f.command("dibd", args...)
		out, err = runFixtureDaemonRefusal(cmd)
		if err == nil || !strings.Contains(out, "joined-host profile") {
			t.Fatalf("daemon must refuse the joined profile: %v\n%s", err, out)
		}
		port := testport.Reserve(t, "tcp", "127.0.0.1:0")
		cmd = f.command("dibd", "-dir", f.backup, "-addr", port.Addr, "-allow-parallel")
		port.Release(t)
		out, err = runFixtureDaemonRefusal(cmd)
		for _, want := range []string{"fenced", "fixture-hub", f.board, f.pin, "serial 7", "-unfence"} {
			if err == nil || !strings.Contains(out, want) {
				t.Fatalf("daemon must refuse the fenced board with %q: %v\n%s", want, err, out)
			}
		}
		if after, err := os.ReadFile(oldLedgerPath); err != nil || !bytes.Equal(after, oldLedger) {
			t.Fatalf("join or refused startup changed the ledger: %v", err)
		}
		if err := os.Rename(f.dir, f.dir+".joined"); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(f.backup, f.dir); err != nil {
			t.Fatal(err)
		}
		cmd = f.command("dibd", "-dir", f.dir, "-unfence")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("deliberate rollback did not clear the fence: %v\n%s", err, out)
		}
		f.startLocal(t)
	})
	t.Run("wrong hub pin", func(t *testing.T) {
		f := newDefaultJoinFixture(t, bins)
		f.pin = strings.Repeat("0", 64)
		if out, err := f.join(f.key); err == nil || !strings.Contains(out, "refusing to trust") {
			t.Fatalf("wrong pin: %v\n%s", err, out)
		}
		assertNoJoinFence(t, f.backup)
	})
	testDefaultJoinIdentityRejections(t, bins)
}

func TestDefaultJoinAuthorityCLI(t *testing.T) {
	// These round trips set the process environment to seed their source
	// fingerprint. Keep them serial while the independent join cases run in parallel.
	bins := defaultJoinBinaries(t)
	t.Run("fresh destination binds before move and return", func(t *testing.T) {
		testAuthorityRoundTrip(t, bins, false)
	})
	t.Run("already joined destination moves and returns with Supgang stopped", func(t *testing.T) {
		testAuthorityRoundTrip(t, bins, true)
	})
	t.Run("original hub aliases stay remote until return", func(t *testing.T) {
		testAuthorityAliasRoundTrip(t, bins)
	})
}

func testAuthorityRoundTrip(t *testing.T, bins string, stopped bool) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("owner-private host binding and local IPC are required")
	}
	const board, joinedHost = "existing-host-id", "joined-destination-fixture"
	f := newDefaultJoinFixtureWithIdentity(t, bins, http.StatusOK,
		`{"host_id":"`+joinedHost+`","node_id":"`+board+`"}`)
	t.Setenv(machineid.EnvOverride, "authority-source-fixture")
	writeJoinFixture(t, filepath.Join(f.backup, "node_id"), board)
	writeJoinFixture(t, filepath.Join(f.backup, "machine"), machineid.Fingerprint()+"\n")
	writeJoinFixture(t, filepath.Join(f.backup, "local.secret"), strings.Repeat("c", 64))
	const source, destination = "authority-source-fixture", "authority-new-destination-fixture"
	supgangPath := filepath.Join(f.home, "absent-supgang")
	if stopped {
		supgangPath = t.TempDir()
		writeNativeFixtureHelper(t, filepath.Join(supgangPath, "supgang"))
	}
	command := func(machine, binary string, args ...string) *exec.Cmd {
		cmd := f.command(binary, args...)
		cmd.Env = append(cmd.Env, "PATH="+supgangPath, "DIBS_TEST_AS_SUPGANG=1", "DIBS_TEST_SUPGANG_SERVICE=stopped",
			machineid.EnvOverride+"="+machine, "DIBS_DIR="+f.dir, "DIBS_NOTIFY=off")
		return cmd
	}
	serve := func(machine string, flags ...string) (string, func()) {
		port := testport.Reserve(t, "tcp", "127.0.0.1:0")
		port.Release(t)
		args := append([]string{"-allow-parallel", "-dir", f.backup, "-addr", port.Addr}, flags...)
		return port.Addr, startBoundMove(t, command(machine, "dibd", args...), port.Addr)
	}
	if out, err := command(source, "dibs", "host", "bind", "--from", f.backup).CombinedOutput(); err != nil {
		t.Fatalf("bind original machine: %v\n%s", err, out)
	}
	sourceAddress, finishSource := serve(source)
	sourceID := assertMovedHostRows(t, f.backup, sourceAddress, "authority-first-source", board, nil)
	finishSource()
	var announced, expected string
	if stopped {
		f.stageEnrolledBinding(t, joinedHost)
		out, err := command(destination, "dibs", "host", "bind", "--from", f.dir).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Bound this computer's existing host ID "+joinedHost) {
			t.Fatalf("adopt enrolled destination: %v\n%s", err, out)
		}
		expected = joinedHost
	} else {
		announced = proveNewDestinationBinding(t, f, command, destination)
	}
	destinationAddress, moved := serve(destination, "-relocate")
	host, err := os.ReadFile(filepath.Join(f.backup, "host_id"))
	destID := strings.TrimSpace(string(host))
	if err != nil || (stopped && destID != expected) ||
		(!stopped && (len(destID) != 32 || !strings.Contains(announced, destID))) {
		moved()
		t.Fatal("the move did not serve the destination's expected identity")
	}
	rows := map[string]string{sourceID: board}
	worker := assertMovedHostRows(t, f.backup, destinationAddress, "authority-destination", destID, rows)
	moved()
	rows[worker] = destID
	returnedAddress, returned := serve(source, "-relocate")
	defer returned()
	assertMovedHostRows(t, f.backup, returnedAddress, "authority-returned-source", board, rows)
}

func (f defaultJoinFixture) stageEnrolledBinding(t *testing.T, host string) {
	t.Helper()
	writeJoinFixture(t, filepath.Join(f.dir, joinedHostMode), "v1\n")
	writeJoinFixture(t, filepath.Join(f.dir, "host_id"), host+"\n")
	writeJoinFixture(t, filepath.Join(f.dir, hostauth.File), f.key+"\n")
	trustDiagnosticServer(t, f.dir, f.hub)
	address := strings.TrimPrefix(f.board, "https://")
	writeJoinFixture(t, filepath.Join(f.dir, "dibs.toml"), "addr = "+strconv.Quote(address)+"\nclient_transport = \"https\"\n")
}

func proveNewDestinationBinding(t *testing.T, f defaultJoinFixture, command func(string, string, ...string) *exec.Cmd, destination string) string {
	t.Helper()
	refusal := command(destination, "dibd", "-relocate", "-allow-parallel", "-dir", f.backup)
	if out, err := runFixtureDaemonRefusal(refusal); err == nil || !strings.Contains(out, "dibs host bind") {
		t.Fatalf("fresh destination did not refuse with the binding hint: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(f.backup, "relocation-pending.json")); !os.IsNotExist(err) {
		t.Fatal("unproven destination wrote a relocation intent")
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(f.dir, "host_id")
	if err := os.Symlink("absent-authority-fixture", unreadable); err != nil {
		t.Fatal(err)
	}
	newBinding := func() *exec.Cmd {
		return command(destination, "dibs", "host", "bind", "--new-board", f.backup)
	}
	if out, err := newBinding().CombinedOutput(); err == nil || !strings.Contains(string(out), "unreadable identity") {
		t.Fatalf("unreadable host evidence did not block minting: %v\n%s", err, out)
	}
	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}
	out, err := newBinding().CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Created and bound a new host ID") {
		t.Fatalf("new destination did not name its binding: %v\n%s", err, out)
	}
	return string(out)
}

func callMovedBoard(t *testing.T, dir, address, tool string, args map[string]any, result any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": tool, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil), Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+address+"/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	secret, err := os.ReadFile(filepath.Join(dir, "local.secret"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dibs-Local", strings.TrimSpace(string(secret)))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var reply struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || len(reply.Result.Content) != 1 {
		t.Fatalf("%s did not return a result: HTTP %d, %v", tool, resp.StatusCode, err)
	}
	if err := json.Unmarshal([]byte(reply.Result.Content[0].Text), result); err != nil {
		t.Fatalf("%s did not return a valid JSON result", tool)
	}
}

func assertMovedHostRows(t *testing.T, dir, address, name, host string, preserved map[string]string) string {
	t.Helper()
	var result struct {
		ID    string `json:"agent_id"`
		Board struct {
			Agents []struct {
				ID    string
				Agent core.AgentInfo
			}
		}
	}
	callMovedBoard(t, dir, address, "register", map[string]any{"name": name, "detail": true}, &result)
	if result.ID == "" {
		t.Fatal("registration did not create a fixture row")
	}
	observed := make(map[string]string)
	for _, row := range result.Board.Agents {
		observed[row.ID] = row.Agent.HostID
	}
	if observed[result.ID] != host {
		t.Fatalf("the serving daemon assigned %q to %q, want %q", result.ID, observed[result.ID], host)
	}
	for id, prior := range preserved {
		if observed[id] != prior {
			t.Fatalf("moving the board changed row %q from host %q to %q", id, prior, observed[id])
		}
	}
	return result.ID
}

func startBoundMove(t *testing.T, cmd *exec.Cmd, address string) func() {
	t.Helper()
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop := sync.OnceFunc(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("moving daemon failed to stop cleanly: %v\n%s", err, output.String())
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			if err := <-done; err != nil {
				t.Logf("moving daemon exited after cleanup escalation: %v", err)
			}
			t.Error("moving daemon did not stop")
		}
		if t.Failed() {
			for line := range strings.SplitSeq(output.String(), "\n") {
				if strings.Contains(line, "wake") {
					t.Log(line)
				}
			}
		}
	})
	t.Cleanup(stop)
	client := &http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		resp, err := client.Post("http://"+address+"/mcp", "application/json", nil)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && resp.Header.Get("X-Dibs-Board") != "" {
			return stop
		}
	}
	stop()
	t.Fatalf("bound move was not ready: %s", output.String())
	return stop
}

func seedFencedJoinLedger(t *testing.T, dir string) {
	t.Helper()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "existing-host-id", box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = led.Close() }()
	op := &core.Op{Kind: core.OpRegister, Name: "before-move", NewToken: "fixture"}
	if err := led.Append(7, time.Now(), op); err != nil {
		t.Fatal(err)
	}
}

func testDefaultJoinIdentityRejections(t *testing.T, bins string) {
	t.Helper()
	for _, test := range []struct {
		name, body, hint string
		status           int
		invalidKey       bool
	}{
		{"foreign HostID", `{"host_id":"foreign-host-id"}`, "belongs to", http.StatusOK, false},
		{"invalid credential", "", "host credential", http.StatusOK, true},
		{"revoked credential", "", "host credential", http.StatusUnauthorized, false},
		{"old hub scope", "", "upgrade the hub", http.StatusForbidden, false},
		{"missing identity route", "", "upgrade the hub", http.StatusNotFound, false},
		{"missing HostID", `{}`, "invalid host identity", http.StatusOK, false},
		{"missing hub node ID", `{"host_id":"existing-host-id"}`, "upgrade the hub", http.StatusOK, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newDefaultJoinFixtureWithIdentity(t, bins, test.status, test.body)
			key := f.key
			if test.invalidKey {
				var err error
				key, _, err = hostauth.New()
				if err != nil {
					t.Fatal(err)
				}
			}
			out, err := f.join(key)
			if strings.Contains(out, key) {
				t.Fatal("refusal leaked a credential")
			}
			if err == nil || !strings.Contains(out, test.hint) {
				t.Fatalf("want %q refusal: %v\n%s", test.hint, err, out)
			}
			if _, err := os.Stat(f.dir); !os.IsNotExist(err) {
				t.Fatalf("refused join created the default profile: %v", err)
			}
			assertNoJoinFence(t, f.backup)
		})
	}
}

func assertNoJoinFence(t *testing.T, dir string) {
	t.Helper()
	if fence, err := paths.ReadBoardFence(dir); err != nil || fence != nil {
		t.Fatalf("unverified join fenced the stopped board: %v, %v", fence, err)
	}
}

type defaultJoinFixture struct {
	bins, home, dir, backup, board, pin, key string
	hub                                      *httptest.Server
}

func newDefaultJoinFixture(t *testing.T, bins string) defaultJoinFixture {
	t.Helper()
	return newDefaultJoinFixtureWithIdentity(t, bins, http.StatusOK, `{"host_id":"existing-host-id","node_id":"fixture-hub"}`)
}

func newDefaultJoinFixtureWithIdentity(t *testing.T, bins string, status int, body string) defaultJoinFixture {
	t.Helper()
	scratch, err := os.MkdirTemp("", "dj-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	home, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".dibs")
	if runtime.GOOS == "darwin" {
		dir = filepath.Join(home, "pinned-profile")
		writeJoinFixture(t, filepath.Join(home, "Library", "Application Support", "org.agenxy.dibs", "service.toml"),
			"version = 1\ndata_dir = "+strconv.Quote(dir)+"\n")
	}
	backup := dir + ".fenced"
	writeJoinFixture(t, filepath.Join(backup, "node_id"), "existing-host-id\n")
	writeJoinFixture(t, filepath.Join(backup, "ledger.jsonl"), "")
	key, _, err := hostauth.New()
	if err != nil {
		t.Fatal(err)
	}
	hub := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(hostauth.Header) != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/host-identity":
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		case "/mcp":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"contents":[{"text":"{\"node\":\"fixture-hub\"}"}]}}`))
		case "/api/hosts":
			_, _ = w.Write([]byte(`{"hosts":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	hub.EnableHTTP2 = true
	hub.StartTLS()
	t.Cleanup(hub.Close)
	return defaultJoinFixture{bins, home, dir, backup, hub.URL, keyPin(hub.Certificate()), key, hub}
}

func writeJoinFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f defaultJoinFixture) command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(filepath.Join(f.bins, name), args...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DIBS_") && !strings.HasPrefix(entry, "SUPGANG_") && !strings.HasPrefix(entry, "HOME=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "HOME="+f.home)
	return cmd
}

func (f defaultJoinFixture) cli(input string, args ...string) (string, error) {
	cmd := f.command("dibs", args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f defaultJoinFixture) join(input string) (string, error) {
	args := []string{"mcp-config", "--board", f.board, "--default", "--from", f.backup, "--pin", f.pin}
	if input != "" {
		args = append(args, "--credential-stdin")
	}
	return f.cli(input, args...)
}

func (f defaultJoinFixture) startLocal(t *testing.T) {
	t.Helper()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	cmd := f.command("dibd", "-dir", f.dir, "-addr", port.Addr, "-allow-parallel")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	port.Release(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		resp, err := http.Get("http://" + port.Addr + "/health")
		if err == nil {
			_ = resp.Body.Close()
			return
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	t.Fatalf("fixture daemon did not listen:\n%s", out.String())
}

func runFixtureDaemonRefusal(cmd *exec.Cmd) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	probe := procexec.Command(ctx, cmd.Path, cmd.Args[1:]...)
	probe.Env = cmd.Env
	out, err := probe.CombinedOutput()
	return string(out), err
}
