// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/supgang"
	"github.com/agenxy/dibs/internal/testexec"
	"github.com/agenxy/dibs/internal/testport"
)

// Only the no-op checkpoint is replaced. All writes, fsyncs, authority reads,
// startup guards and final identity wiring are the real daemon's production
// entry. A kill after rename but before directory sync is included explicitly.
func TestRelocationRecoversAfterEveryFilesystemCrashPoint(t *testing.T) {
	binary, helper := buildRelocationCrashFixture(t)
	t.Run("live-proof", func(t *testing.T) {
		proveRelocationCrashPoints(t, binary, helper, false)
	})
	t.Run("bound-with-supgang-stopped", func(t *testing.T) {
		proveRelocationCrashPoints(t, binary, helper, true)
	})
}

func TestMarkedPlainCopyRelocationLeavesBoardAndHostUnchanged(t *testing.T) {
	binary, helper := buildRelocationCrashFixture(t)
	for _, snapshotOnly := range []bool{false, true} {
		name := "journal"
		if snapshotOnly {
			name = "snapshot"
		}
		t.Run(name, func(t *testing.T) {
			sourceHome, destinationHome := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
			dir := privateDaemonFixtureDir(t)
			bootIncidentFixture(t, sourceHome, dir, "", "-require-incident-floor")
			if snapshotOnly {
				compactProtectedFixture(t, dir)
			}
			// Model a plain cold copy on the destination, without a restore
			// marker or authority from the source machine.
			if err := os.Remove(filepath.Join(dir, "lock")); err != nil {
				t.Fatal(err)
			}
			boardBefore, homeBefore := fixtureBoardBytes(t, dir), fixtureBoardBytes(t, destinationHome)
			env := relocationCLIEnv(t, dir, helper, strings.Repeat("c", 64))
			env = append(env, "HOME="+destinationHome)
			result := runRelocationCLI(t, binary, dir, env, "", "-relocate")
			if result.code == 0 || !strings.Contains(result.log, "signed custodian recovery") {
				t.Fatalf("marked copy was not refused by the incident preflight: %+v", result)
			}
			if !maps.Equal(boardBefore, fixtureBoardBytes(t, dir)) ||
				!maps.Equal(homeBefore, fixtureBoardBytes(t, destinationHome)) {
				t.Fatal("refused relocation changed board files or the destination's authority")
			}
		})
	}
}

func proveRelocationCrashPoints(t *testing.T, binary, helper string, bound bool) {
	t.Helper()
	identityFile := supgang.NodeIDFile
	if bound {
		identityFile = "host_id"
	}
	stages := []string{"identity-settled"}
	for _, name := range []string{relocationPendingFile, ledgerHostMachineFile, departedFile, identityFile, machineFile} {
		for _, step := range []string{"temp-written", "temp-synced", "renamed", "durable"} {
			stages = append(stages, name+":"+step)
		}
	}
	for _, name := range []string{supgang.NodeIDFile, "host_id", supgang.PendingNodeIDFile, relocationPendingFile} {
		stages = append(stages, name+":removed", name+":remove-durable")
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			dir, a, b := returningBoardIn(t, qShortDir(t))
			origin := machineid.Fingerprint()
			if err := writeLines(filepath.Join(dir, ledgerHostMachineFile), []string{origin}); err != nil {
				t.Fatal(err)
			}
			if err := writeLines(filepath.Join(dir, departedFile), []string{a, boardNode}); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"host_id", supgang.PendingNodeIDFile} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(b+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "node_id"), []byte(boardNode), 0o600); err != nil {
				t.Fatal(err)
			}
			// Supply an actual stopped journal and key before asking
			// startup to verify that this is a legacy copy.
			if _, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "ledger.jsonl"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			env := relocationCLIEnv(t, dir, helper, a)
			if bound {
				for _, entry := range env {
					if home, ok := strings.CutPrefix(entry, "HOME="); ok {
						t.Setenv("HOME", home)
					}
				}
				if err := hostidentity.Bind(boardNode, a, []string{dir}); err != nil {
					t.Fatal(err)
				}
				env = append(env, `DIBS_TEST_RELOCATION_SUPGANG_RESPONSE={"schema":"supgang.status/v4","status":"ok","node_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","service":"stopped"}`)
			}
			crash := runRelocationCLI(t, binary, dir, env, stage, "-relocate")
			if crash.code != 91 {
				t.Fatalf("setup: real daemon did not reach crash point %s: exit=%d\n%s", stage, crash.code, crash.log)
			}
			pending, err := readPendingRelocation(dir)
			if err != nil {
				t.Fatalf("atomic marker became unreadable after crash: %v", err)
			}
			// No op may be written before a pending transaction commits.
			if pending != nil {
				before, err := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
				if err != nil {
					t.Fatal(err)
				}
				for _, mode := range [][]string{nil, {"-check"}, {"-check", "-relocate"}, {"-unfence"}} {
					refused := runRelocationCLI(t, binary, dir, env, "", mode...)
					if refused.code == 0 || !strings.Contains(refused.log, "dibd -relocate -dir") {
						t.Fatalf("pending transaction served or lost its correction in %v: %d\n%s", mode, refused.code, refused.log)
					}
				}
				after, err := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("a refused startup wrote a ledger op")
				}
			}
			// Retry from the preserved source ids, even if machine was already
			// updated or the old remembered host files were removed.
			if pending != nil || readTrimmed(filepath.Join(dir, machineFile)) != machineid.Fingerprint() {
				retry := runRelocationCLI(t, binary, dir, env, "identity-settled", "-relocate")
				if retry.code != 91 {
					t.Fatalf("retry did not settle the intended identity: %d\n%s", retry.code, retry.log)
				}
			}
			if strings.Contains(stage, relocationPendingFile+":remove") {
				// Clearing was complete, so an ordinary startup must now serve A.
				assertRelocationCLIServesHost(t, binary, dir, env, a)
			} else {
				// The final retry clears the marker after identity-settled, then
				// exits at the durable removal rather than starting a server.
				committed := runRelocationCLI(t, binary, dir, env, relocationPendingFile+":remove-durable", "-relocate")
				if committed.code != 91 {
					t.Fatalf("retry could not commit: %d\n%s", committed.code, committed.log)
				}
				assertRelocationCLIServesHost(t, binary, dir, env, a)
			}
			if pending, err := readPendingRelocation(dir); err != nil || pending != nil {
				t.Fatalf("successful recovery left a marker: %v", err)
			}
			if ids := departedIDs(dir); !slices.Equal(ids, []string{b}) {
				t.Fatalf("crash lost B departure or failed to restore A and its alias: %v", ids)
			}
			if readTrimmed(filepath.Join(dir, ledgerHostMachineFile)) != origin {
				t.Fatal("crash lost the original ledger alias placement")
			}
		})
	}
}

func buildRelocationCrashFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(wd, "relocation_pending.go")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const needle = "func relocationCheckpoint(string) {}"
	if strings.Count(string(source), needle) != 1 {
		t.Fatal("setup: relocation checkpoint boundary changed")
	}
	replacement := `func relocationCheckpoint(stage string) {
 if stage == os.Getenv("DIBS_TEST_RELOCATION_CRASH") { os.Exit(91) }
}`
	changed := filepath.Join(dir, "relocation_pending.go")
	if err := os.WriteFile(changed, []byte(strings.Replace(string(source), needle, replacement, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"Replace": map[string]string{path: changed}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "dibd-crash")
	ctx, cancel := testexec.BuildContext(t, 3*time.Minute)
	defer cancel()
	compile := procexec.Command(ctx, "go", "build", "-overlay="+overlay, "-o", binary, ".")
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("setup: build real crash-point daemon: %v\n%s", err, out)
	}
	helper := filepath.Join(dir, "supgang")
	if err := os.WriteFile(helper, testexec.NativeFixtureImage(t), 0o700); err != nil {
		t.Fatal(err)
	}
	prepare := exec.Command(helper, "--dibs-test-prepare")
	prepare.Env = nativeProbeEnv(t.TempDir(), "", "")
	testexec.PrepareExecutable(t, prepare)
	prepare = exec.Command(binary, "-man")
	prepare.Env = nativeProbeEnv(t.TempDir(), "", "")
	testexec.PrepareExecutable(t, prepare)
	return binary, helper
}

func relocationCLIEnv(t *testing.T, dir, helper, host string) []string {
	t.Helper()
	env := nativeProbeEnv(t.TempDir(), "", "")
	env = append(env, "DIBS_DIR="+dir, "DIBS_MACHINE_ID=synthetic-A", "DIBS_NOTIFY=off",
		"PATH="+filepath.Dir(helper)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DIBS_TEST_RELOCATION_SUPGANG_RESPONSE="+fmt.Sprintf(
			`{"schema":"supgang.status/v4","status":"ok","node_id":%q,"service":"running"}`, host))
	return env
}

type relocationCLIResult struct {
	code int
	log  string
}

func runRelocationCLI(t *testing.T, binary, dir string, env []string, crash string, flags ...string) relocationCLIResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	args := append([]string{"-dir", dir, "-allow-parallel", "-addr", port.Addr}, flags...)
	cmd := procexec.Command(ctx, binary, args...)
	cmd.Env = append(append([]string{}, env...), "DIBS_TEST_RELOCATION_CRASH="+crash)
	port.Release(t)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("daemon hung instead of reaching/refusing crash point: %v\n%s", ctx.Err(), out)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return relocationCLIResult{exit.ExitCode(), string(out)}
	}
	if err != nil {
		t.Fatalf("setup: launch crash daemon: %v", err)
	}
	return relocationCLIResult{0, string(out)}
}

func assertRelocationCLIServesHost(t *testing.T, binary, dir string, env []string, host string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	cmd := procexec.Command(ctx, binary, "-dir", dir, "-allow-parallel", "-addr", port.Addr)
	cmd.Env = append(append([]string{}, env...), "DIBS_TEST_RELOCATION_CRASH=")
	var logs qDaemonLogs
	cmd.Stdout, cmd.Stderr = &logs, &logs
	port.Release(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Logf("owned daemon cleanup after verified response: %v", err)
		}
	}()
	client := &http.Client{Timeout: time.Second}
	secret, err := os.ReadFile(filepath.Join(dir, "local.secret"))
	if err != nil {
		t.Fatal(err)
	}
	var last string
	ready := false
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+port.Addr+"/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			last = err.Error()
			continue
		}
		data, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		last = string(data)
		if res.StatusCode == http.StatusUnauthorized && res.Header.Get("X-Dibs-Board") == boardconfig.BoardFingerprint(boardNode) {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("recovered daemon never proved fixture identity: %s\n%s", last, logs.String())
	}
	// One actual write after read-only readiness, not a loop replaying writes.
	// Its detailed row must be stamped with settled A, not copied B.
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register","arguments":{"name":"after-crash","detail":true}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+port.Addr+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dibs-Local", strings.TrimSpace(string(secret)))
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var rpc struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &rpc) != nil || len(rpc.Result.Content) != 1 {
		t.Fatalf("fixture registration returned no MCP tool result: %s", data)
	}
	var registered struct {
		AgentID string `json:"agent_id"`
		Board   struct {
			Agents []struct {
				ID    string         `json:"id"`
				Agent core.AgentInfo `json:"agent"`
			} `json:"agents"`
		} `json:"board"`
	}
	if err := json.Unmarshal([]byte(rpc.Result.Content[0].Text), &registered); err != nil {
		t.Fatal(err)
	}
	correct := false
	for _, row := range registered.Board.Agents {
		if row.ID == registered.AgentID && row.Agent.HostID == host {
			correct = true
		}
	}
	if registered.AgentID == "" || !correct {
		t.Fatalf("recovered production daemon did not stamp intended host %s: %s\n%s", host, data, logs.String())
	}
}
