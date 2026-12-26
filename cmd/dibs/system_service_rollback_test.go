// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
	"github.com/agenxy/dibs/internal/testport"
)

// Two distinct stamped builds enter the actual daemon startup, candidate
// -check and MCP writer paths. No launchd, root operation or live board is used.
// This qualifies the documented stopped-copy procedure, not historical readers.
func TestSystemServiceAdminWayBackRestoresWholeBoardAndMarker(t *testing.T) {
	root := cliIPCProfile(t)
	dir := filepath.Join(root, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	seedOfflineUpgradeBoard(t, dir)
	old, candidate := filepath.Join(root, "old-dibd"), filepath.Join(root, "new-dibd")
	for binary, version := range map[string]string{old: "0.0.48", candidate: "0.0.49"} {
		buildCLIFixture(t, binary, "../dibd", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version="+version)
	}
	first := startSystemTestDaemon(t, old, dir, root)
	first.register(t, "before-update")
	beforeCheck := systemStoppedManifest(t, dir)
	check := procexec.Command(t.Context(), candidate, "-dir", dir, "-check")
	check.Env = first.cmd.Env
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("candidate preflight before stop refused: %v %s", err, out)
	}
	if !reflect.DeepEqual(beforeCheck, systemStoppedManifest(t, dir)) {
		t.Fatal("candidate preflight changed the running board")
	}
	first.stop(t)
	if version, err := boardbackup.ServingBuild(dir); err != nil || version != "0.0.48" {
		t.Fatal("old writer marker not established", version, err)
	}
	kept := filepath.Join(root, "kept-stopped")
	systemStoppedCopy(t, dir, kept)
	manifest := systemStoppedManifest(t, kept)
	second := startSystemTestDaemon(t, candidate, dir, root)
	second.register(t, "after-update")
	second.stop(t)
	if version, err := boardbackup.ServingBuild(dir); err != nil || version != "0.0.49" {
		t.Fatal("candidate writer marker not established", version, err)
	}
	quarantine := filepath.Join(root, "newer-stopped")
	if err := os.Rename(dir, quarantine); err != nil {
		t.Fatal(err)
	}
	newerManifest := systemStoppedManifest(t, quarantine)
	assertSystemColdAgent(t, quarantine, "after-update", true)
	systemStoppedCopy(t, kept, dir)
	// Negative control: retaining the newer marker invalidates the whole-copy
	// comparison BEFORE boot, even when the old ledger and snapshot are present.
	marker, err := os.ReadFile(filepath.Join(quarantine, "serving-build.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "serving-build.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(manifest, systemStoppedManifest(t, dir)) {
		t.Fatal("whole-copy comparison ignored a retained newer serving-build.json")
	}
	marker, err = os.ReadFile(filepath.Join(kept, "serving-build.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "serving-build.json"), marker, 0o600); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(manifest, systemStoppedManifest(t, dir)) {
		t.Fatal("restored whole folder differs before old boot")
	}
	assertSystemColdAgent(t, dir, "before-update", true)
	assertSystemColdAgent(t, dir, "after-update", false)
	check = procexec.Command(t.Context(), old, "-dir", dir, "-check")
	check.Env = first.cmd.Env
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("restored old preflight refused: %v %s", err, out)
	}
	restored := startSystemTestDaemon(t, old, dir, root)
	body := restored.board(t)
	if !bytes.Contains(body, []byte("before-update")) || bytes.Contains(body, []byte("after-update")) {
		t.Fatal("old serving board did not reproduce the selected recovery point", string(body))
	}
	restored.stop(t)
	if !reflect.DeepEqual(manifest, systemStoppedManifest(t, kept)) ||
		!reflect.DeepEqual(newerManifest, systemStoppedManifest(t, quarantine)) {
		t.Fatal("way back changed a retained cold folder")
	}
}

func assertSystemColdAgent(t *testing.T, dir, name string, want bool) {
	t.Helper()
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := ledger.OpenReadOnly(filepath.Join(dir, "ledger.jsonl"), "app-fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	state := core.NewState("app-fixture", core.DefaultLimits())
	if _, err := log.Replay(state); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, agent := range state.Agents {
		found = found || agent.Name == name
	}
	if found != want {
		t.Fatalf("cold folder agent %q present=%t, want %t", name, found, want)
	}
}

type systemTestDaemon struct {
	cmd     *exec.Cmd
	done    chan error
	stopped bool
	client  *http.Client
	url     string
	secret  string
}

func startSystemTestDaemon(t *testing.T, binary, dir, root string, extra ...string) *systemTestDaemon {
	t.Helper()
	return startSystemTestDaemonWithEnv(t, binary, dir, root, nil, extra...)
}

func startSystemTestDaemonWithEnv(
	t *testing.T, binary, dir, root string, extraEnv []string, extra ...string,
) *systemTestDaemon {
	t.Helper()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	f := &systemTestDaemon{done: make(chan error, 1), url: "https://" + port.Addr}
	args := append([]string{"-allow-parallel", "-dir", dir, "-addr", f.url}, extra...)
	f.cmd = procexec.Command(t.Context(), binary, args...)
	f.cmd.Env = append(diagnosticFixtureEnv(filepath.Join(root, "service-home"), dir, f.url),
		"DIBS_NOTIFY=off", "DIBS_TEST_FORBID_APP_OPEN=1", "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
	f.cmd.Env = append(f.cmd.Env, extraEnv...)
	log, err := os.CreateTemp(root, "daemon-*.log")
	if err != nil {
		t.Fatal(err)
	}
	f.cmd.Stdout, f.cmd.Stderr = log, log
	prepare := procexec.Command(t.Context(), binary, "--help")
	prepare.Env = f.cmd.Env
	testexec.PrepareExecutable(t, prepare)
	port.Release(t)
	if err := f.cmd.Start(); err != nil {
		_ = log.Close()
		t.Fatal(err)
	}
	go func() { f.done <- f.cmd.Wait() }()
	t.Cleanup(func() {
		if !f.stopped {
			_ = f.cmd.Process.Kill()
			if err := <-f.done; err != nil {
				t.Logf("disposable daemon cleanup: %v", err)
			}
		}
		_ = log.Close()
		if f.client != nil {
			f.client.CloseIdleConnections()
		}
		if t.Failed() {
			out, _ := os.ReadFile(log.Name())
			t.Logf("disposable daemon log: %s", out)
		}
	})
	f.waitReady(t, dir)
	return f
}

func (f *systemTestDaemon) waitReady(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-f.done:
			f.stopped = true
			t.Fatal("disposable daemon exited before ready", err)
		default:
		}
		ca, err := os.ReadFile(filepath.Join(dir, "tls-ca.pem"))
		secret, serr := os.ReadFile(filepath.Join(dir, "local.secret"))
		pool := x509.NewCertPool()
		if err == nil && serr == nil && pool.AppendCertsFromPEM(ca) {
			if f.client == nil {
				f.client = &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
					TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool},
				}}
			}
			resp, err := f.client.Get(f.url + "/livez")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					f.secret = strings.TrimSpace(string(secret))
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("disposable daemon readiness timed out")
}

func (f *systemTestDaemon) stop(t *testing.T) {
	t.Helper()
	f.client.CloseIdleConnections()
	if err := f.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-f.done:
		f.stopped = true
		if err != nil {
			t.Fatal("disposable daemon graceful stop failed", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("disposable daemon did not release its writer")
	}
}

func (f *systemTestDaemon) register(t *testing.T, name string) {
	t.Helper()
	var result struct {
		Error  any
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	code, err := postJSON(f.client, f.url+"/mcp", map[string]string{
		"X-Dibs-Local": f.secret, "MCP-Protocol-Version": "2026-07-28",
	}, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": "register", "arguments": map[string]any{
			"name": name, "nonce": name + "-fixture-long-nonce",
			"description": "disposable rollback fixture", "kind": "persistent",
		},
	}}, &result)
	if err != nil || code != 200 || result.Error != nil || result.Result.IsError || len(result.Result.Content) == 0 {
		t.Fatalf("candidate did not accept actual MCP write: HTTP%d %v %+v", code, err, result)
	}
}

func (f *systemTestDaemon) board(t *testing.T) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.url+"/api/board", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dibs-Local", f.secret)
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode != 200 || !json.Valid(body) {
		t.Fatal("restored board unavailable", err, resp.StatusCode)
	}
	return body
}
