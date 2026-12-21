// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

func TestDefaultJoinCLI(t *testing.T) {
	bins := t.TempDir()
	for _, name := range []string{"dibs", "dibd"} {
		pkg := "."
		if name == "dibd" {
			pkg = "../dibd"
		}
		cmd := exec.Command("go", "build", "-o", filepath.Join(bins, name), pkg)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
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
	return defaultJoinFixture{bins, home, dir, backup, hub.URL, keyPin(hub.Certificate()), key}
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
