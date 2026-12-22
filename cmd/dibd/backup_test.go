// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestLiveBackupCapturesCommittedPrefixOverOwnerIPC(t *testing.T) {
	dir := qShortDir(t)
	addr, _, logs := qStartBoardCaptured(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	local := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil)}
	url := "http://" + addr
	reg := backupFixtureTool(t, ctx, local, url, "register", map[string]any{"name": "backup-sender"})
	rec := backupFixtureTool(t, ctx, local, url, "register", map[string]any{"name": "backup-recipient"})
	payload := []byte("a retained attachment")
	blob := backupFixtureTool(t, ctx, local, url, "put_blob", map[string]any{
		"token": reg["token"], "data": base64.StdEncoding.EncodeToString(payload), "mime": "text/plain",
	})
	blobID, ok := blob["blob"].(string)
	if !ok {
		t.Fatalf("put_blob did not return its id: %v", blob)
	}
	if err := os.WriteFile(filepath.Join(dir, "out", "materialized"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	var sent atomic.Int32
	first := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for ctx.Err() == nil {
			if _, err := backupToolCall(ctx, local, url, "send", map[string]any{
				"token": reg["token"], "to": rec["agent_id"], "type": "notify", "body": "mail written during the backup fixture",
			}); err != nil {
				if ctx.Err() == nil {
					t.Errorf("fixture writer: %v", err)
				}
				return
			}
			if sent.Add(1) == 5 {
				close(first)
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-writerDone })
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal("fixture writer never reached five writes")
	}
	for _, tc := range []struct {
		client *http.Client
		header string
	}{{http.DefaultClient, "capture"}, {local, ""}} {
		request, _ := http.NewRequestWithContext(ctx, http.MethodPost, url+boardbackup.CapturePath, nil)
		request.Header.Set("X-Dibs-Backup", tc.header)
		request.Header.Set("X-Dibs-Local", qFixtureSecret)
		response, err := tc.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNotFound && response.StatusCode != http.StatusForbidden {
			t.Fatalf("backup exposed without its owner IPC and purpose header: HTTP %d", response.StatusCode)
		}
	}

	request, _ := http.NewRequestWithContext(ctx, http.MethodPost, url+boardbackup.CapturePath, nil)
	request.Header.Set("X-Dibs-Backup", "capture")
	response, err := local.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
		t.Fatalf("capture HTTP %d: %s", response.StatusCode, body)
	}
	copied := t.TempDir()
	manifest, err := boardbackup.Unpack(ctx, response.Body, copied, 64<<20)
	if err != nil || response.Trailer.Get(boardbackup.CompleteHeader) != "yes" {
		t.Fatalf("capture did not finish: %v, %v", err, response.Trailer)
	}
	cancel()
	<-writerDone
	state, box, err := boardbackup.Replay(copied, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if state.Blobs[blobID] == nil {
		t.Fatal("capture lost a retained attachment")
	}
	if err := boardbackup.CheckBlobs(t.Context(), copied, box, state); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(copied, "out")); !os.IsNotExist(err) {
		t.Fatal("capture included materialized plaintext")
	}
	if n := len(state.Inbox(rec["agent_id"].(string))); n < 5 || n > int(sent.Load()) {
		t.Fatalf("unexpected committed mail count in backup: %d of %d", n, sent.Load())
	}
	for _, line := range strings.Split(logs(), "\n") {
		if strings.Contains(line, "writer_pause=") {
			t.Log(line)
		}
	}

	path := filepath.Join(copied, "ledger.jsonl")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("torn tail")
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := boardbackup.Replay(copied, manifest); err == nil || !strings.Contains(err.Error(), "torn") {
		t.Fatalf("strict verification accepted a torn tail: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.HasSuffix(data, []byte("torn tail")) {
		t.Fatal("strict replay modified the staged ledger")
	}
}

func backupFixtureTool(t *testing.T, ctx context.Context, client *http.Client, url, name string, args map[string]any) map[string]any {
	t.Helper()
	result, err := backupToolCall(ctx, client, url, name, args)
	if err != nil {
		t.Fatalf("setup %s: %v", name, err)
	}
	return result
}

func backupToolCall(ctx context.Context, client *http.Client, url, name string, args map[string]any) (map[string]any, error) {
	data, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/mcp", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Dibs-Local", qFixtureSecret)
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	resp, err := client.Do(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
	if err != nil || resp.StatusCode != http.StatusOK || result.Result.IsError || len(result.Result.Content) != 1 {
		return nil, fmt.Errorf("MCP HTTP %d: %w, %v", resp.StatusCode, err, result.Result.Content)
	}
	var decoded map[string]any
	err = json.Unmarshal([]byte(result.Result.Content[0].Text), &decoded)
	return decoded, err
}

func TestEncryptedBackupRestoresColdAndRefusesUnsignedReceipt(t *testing.T) {
	dir := qShortDir(t)
	addr, stop, _ := qStartBoardCaptured(t, dir, "PATH=/usr/bin:/bin")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil)}
	const liveNonce = "restored-live-recovery-fixture"
	worker := backupFixtureTool(t, ctx, client, "http://"+addr, "register", map[string]any{
		"name": "restore-worker", "nonce": liveNonce,
	})
	for _, name := range []string{"harness-nonces.json", "harness-session-nonces-v1.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"live":"`+liveNonce+`","old":"expired-private"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2048 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("unclassified-fixture-%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	custody := filepath.Join(t.TempDir(), "custody")
	hub := machineid.Fingerprint()
	signer, err := boardbackup.InitSigningKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	storage := strings.Repeat("b", 32)
	if err := boardbackup.MakeRecoveryKey(custody, hub, storage, signer); err == nil {
		t.Fatal("the hub could mint its own recovery private key")
	}
	prior := os.Getenv(machineid.EnvOverride)
	t.Setenv(machineid.EnvOverride, "backup-test-third-computer")
	if err := boardbackup.MakeRecoveryKey(custody, hub, storage, signer); err != nil {
		t.Fatal(err)
	}
	t.Setenv(machineid.EnvOverride, prior)
	enrollment, err := boardbackup.ReadEnrollment(filepath.Join(custody, boardbackup.EnrollmentFile))
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "board.age")
	receipt, err := boardbackup.Export(ctx, dir, archive, enrollment)
	if err != nil {
		t.Fatal(err)
	}
	sender := backupFixtureTool(t, ctx, client, "http://"+addr, "register", map[string]any{"name": "post-cut-sender"})
	backupFixtureTool(t, ctx, client, "http://"+addr, "send", map[string]any{
		"token": sender["token"], "to": worker["agent_id"], "type": "notify", "body": "written after verified cut",
	})
	stop()
	if err := os.Rename(dir, dir+"-fenced"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir + "-fenced") })

	recovery := filepath.Join(custody, boardbackup.RecoveryIdentityFile)
	target := filepath.Join(qShortDir(t), "restore")
	wrong := receipt
	wrong.SHA256 = strings.Repeat("a", 64)
	if _, err := boardbackup.Restore(ctx, archive, recovery, wrong, target); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatalf("restore accepted an altered receipt or failed for the wrong reason: %v", err)
	}
	unsigned := receipt
	unsigned.Sig = nil
	if _, err := boardbackup.Restore(ctx, archive, recovery, unsigned, target); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatalf("restore accepted an unsigned receipt whose digest matched: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("a failed restore exposed a board directory")
	}
	cut, err := boardbackup.Restore(ctx, archive, recovery, receipt, target)
	if err != nil || cut.Head != receipt.Cut.Head || cut.Serial != receipt.Cut.Serial {
		t.Fatalf("restore did not reproduce the verified cut: %+v %v", cut, err)
	}
	if cut.UnknownCount != 2048 || len(cut.Unknown) != 8 {
		t.Fatalf("unexpected bounded inventory: count %d and sample %q", cut.UnknownCount, cut.Unknown)
	}
	if err := prepareBoardDirectory(target, false, false); err == nil || !strings.Contains(err.Error(), "-relocate") {
		t.Fatalf("restored directory did not stay cold: %v", err)
	}
	if err := prepareBoardDirectory(target, false, true); err != nil {
		t.Fatalf("restored directory refused relocation preflight: %v", err)
	}
	state, _, err := boardbackup.Replay(target, cut)
	if err != nil || state.AgentByToken(worker["token"].(string)) == nil {
		t.Fatalf("could not recover the original credential: %v", err)
	}
	for _, name := range []string{"harness-nonces.json", "harness-session-nonces-v1.json"} {
		cache, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || !bytes.Contains(cache, []byte(liveNonce)) || bytes.Contains(cache, []byte("expired-private")) {
			t.Fatalf("restored cache %s must contain only the live credential: %v", name, err)
		}
	}
	if state.AgentByToken(worker["token"].(string)).Nonce != liveNonce {
		t.Fatal("the restored harness nonce does not match the mailbox")
	}
	if err := boardbackup.CheckRestoreCut(target, cut.Node, cut.Serial+1, cut.Head); err == nil {
		t.Fatal("promotion accepted a replay beyond the verified cut")
	}
	if _, err := boardbackup.Restore(ctx, archive, recovery, receipt, target); err == nil {
		t.Fatal("restore overwrote an existing directory")
	}
	promoteBackupFixture(t, ctx, target, worker["token"].(string), cut.Node, false)
	boundTarget := filepath.Join(qShortDir(t), "restore-bound")
	if _, err := boardbackup.Restore(ctx, archive, recovery, receipt, boundTarget); err != nil {
		t.Fatal(err)
	}
	promoteBackupFixture(t, ctx, boundTarget, worker["token"].(string), cut.Node, true)
}

func promoteBackupFixture(t *testing.T, ctx context.Context, dir, token, sourceHost string, bound bool) {
	t.Helper()
	helper := filepath.Join(t.TempDir(), "supgang")
	if err := os.WriteFile(helper, testexec.NativeFixtureImage(t), 0o700); err != nil {
		t.Fatal(err)
	}
	prepare := exec.Command(helper, "--dibs-test-prepare")
	prepare.Env = nativeProbeEnv(t.TempDir(), "", "")
	testexec.PrepareExecutable(t, prepare)
	host := strings.Repeat("c", 64)
	const machine = "backup-destination-fixture"
	env := []string{
		"DIBS_Q_RELOCATE=1", "DIBS_MACHINE_ID=" + machine, "DIBS_NOTIFY=off",
		"PATH=" + filepath.Dir(helper) + ":/usr/bin:/bin",
		`DIBS_TEST_RELOCATION_SUPGANG_RESPONSE={"schema":"supgang.status/v4","status":"ok","node_id":"` + host + `","service":"running"}`,
	}
	if bound {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv(machineid.EnvOverride, machine)
		if err := hostidentity.Bind(sourceHost, host, []string{dir}); err != nil {
			t.Fatal(err)
		}
		env = append(env, "HOME="+home, "PATH="+filepath.Join(home, "no-supgang"))
	}
	addr, stop, _ := qStartBoardCaptured(t, dir, env...)
	defer stop()
	client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil)}
	inbox := backupFixtureTool(t, ctx, client, "http://"+addr, "inbox", map[string]any{"token": token})
	raw, err := json.Marshal(inbox)
	if err != nil || bytes.Contains(raw, []byte("written after verified cut")) {
		t.Fatalf("promoted board exposed a post-cut write: %s, %v", raw, err)
	}
	newcomer := backupFixtureTool(t, ctx, client, "http://"+addr, "register", map[string]any{
		"name": "after-restore", "detail": true,
	})
	raw, err = json.Marshal(newcomer)
	if err != nil || !bytes.Contains(raw, []byte(host)) {
		t.Fatalf("promoted board did not bind its own host identity: %s, %v", raw, err)
	}
	if err := boardbackup.CheckRestoreStart(dir, false); err != nil {
		t.Fatalf("committed relocation did not clear the cold marker: %v", err)
	}
	if !strings.Contains(readTrimmed(filepath.Join(dir, departedFile)), sourceHost) {
		t.Fatal("promotion lost the source host fence")
	}
}
