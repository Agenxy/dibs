// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestJoinedAntigravityCheckInAndWakeThroughHostBridge(t *testing.T) {
	const host = "antigravity-joiner"
	const conversation = "019dfea4-5f0a-7e37-9bd3-f66ed55630a1"
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	eng := startupEngine(t, t.TempDir())
	key := enrollAntigravityFixture(t, eng, host)
	otherKey := enrollAntigravityFixture(t, eng, "another-joiner")
	reports := make(chan antigravityBridgeReceipt, 8)
	hub := startAntigravityWakeHub(t, eng, reports)
	profile := cliIPCProfile(t)
	pinAntigravityWakeHub(t, hub, profile, key)
	cwd := t.TempDir()

	b := newWakeBridge(hub.URL, "fixture-joined-host", host, nil)
	b.antigravity = true
	submitted := make(chan string, 1)
	b.verifyAntigravity = func(_ context.Context, thread, workspace string) error {
		if thread != conversation || workspace != cwd {
			t.Errorf("fixture app received conversation %q in %q", thread, workspace)
		}
		return nil
	}
	b.prepareAntigravity = func(ctx context.Context, thread, workspace string) (func(context.Context, string) error, error) {
		if err := b.verifyAntigravity(ctx, thread, workspace); err != nil {
			return nil, err
		}
		return func(_ context.Context, notice string) error {
			submitted <- notice
			return nil
		}, nil
	}
	b.run = func(_, _ []string, _, _ string, _, _ time.Duration) wakeexec.CommandOutcome {
		t.Error("native Antigravity delivery ran a configured command")
		return wakeexec.CommandOutcome{}
	}
	b.show = harnessenv.Shower{Open: func([]string) error {
		t.Error("native Antigravity delivery asked to open a window")
		return nil
	}}
	recip := antigravityWakeTool(t, hub, key, "register", map[string]any{
		"name": "desktop-worker", "nonce": "desktop-worker-nonce", "kind": "persistent",
		"harness": antigravity.Client, "cwd": cwd,
	}, nil, false)
	token := recip["token"].(string)
	meta := map[string]any{antigravity.BridgeMeta: true, antigravity.ConversationMeta: conversation}
	antigravityWakeTool(t, hub, otherKey, "check_in", map[string]any{"token": token}, meta, true)
	antigravityWakeTool(t, hub, key, "check_in", map[string]any{"token": token}, meta, false)
	done := make(chan error, 1)
	go func() { defer close(done); done <- b.attachOnce(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("closing the fixture stream: %v", err)
		}
	}()
	waitAntigravityBridge(t, ctx, eng, done)

	checked := waitAntigravityReceipt(t, ctx, reports)
	if !checked.accepted || !checked.OK || checked.Attestation == "" {
		t.Fatal("the attached bridge did not verify the candidate as a read-only check")
	}
	for _, credential := range []string{key, otherKey} {
		rejectRepeatedAntigravityReceipt(t, ctx, hub, credential, checked.WakeResult)
		if rejected := waitAntigravityReceipt(t, ctx, reports); rejected.accepted {
			t.Fatal("the writer accepted a finished challenge")
		}
	}
	select {
	case <-submitted:
		t.Fatal("the read-only attestation submitted app input")
	default:
	}

	sender := antigravityWakeTool(t, hub, otherKey, "register", map[string]any{
		"name": "mail-sender", "nonce": "wake-sender-nonce",
	}, nil, false)["token"].(string)
	antigravityWakeTool(t, hub, otherKey, "check_in", map[string]any{"token": sender}, nil, false)
	antigravityWakeTool(t, hub, otherKey, "send", map[string]any{
		"token": sender, "to": recip["agent_id"], "type": "question", "body": "private test body",
	}, nil, false)
	select {
	case got := <-submitted:
		if want := wakeexec.Compose("question"); got != want {
			t.Fatalf("app input %q, want factual notice %q", got, want)
		}
	case <-ctx.Done():
		t.Fatal("no native input reached the destination app fixture after check-in and mail")
	}
	woke := waitAntigravityReceipt(t, ctx, reports)
	if !woke.accepted || !woke.OK || woke.Attestation != "" || woke.NativeDelivery != "accepted" {
		t.Fatal("hub did not receive native acceptance from the host bridge")
	}
}

func rejectRepeatedAntigravityReceipt(
	t *testing.T, ctx context.Context, hub *httptest.Server, credential string, receipt engine.WakeResult,
) {
	t.Helper()
	body, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hub.URL+"/api/wake-result", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(hostauth.Header, credential)
	resp, err := hub.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("completed challenge replay returned %s", resp.Status)
	}
}

func enrollAntigravityFixture(t *testing.T, eng *engine.Engine, id string) string {
	t.Helper()
	res, err := eng.HostCredentialByHuman(t.Context(), "add", id, id)
	key, _ := res["credential"].(string)
	if err != nil || key == "" {
		t.Fatalf("setup could not enroll %s: %v", id, err)
	}
	return key
}

type antigravityBridgeReceipt struct {
	engine.WakeResult
	accepted bool
}

// Use the real MCP listener and engine. This TLS wrapper provides the same
// joined principal to the writer that dibd's authenticated join listener does.
func startAntigravityWakeHub(
	t *testing.T, eng *engine.Engine, reports chan<- antigravityBridgeReceipt,
) *httptest.Server {
	t.Helper()
	api := mcp.New(eng)
	mux := http.NewServeMux()
	mux.Handle("/mcp", api)
	mux.HandleFunc("/api/wake-result", func(w http.ResponseWriter, r *http.Request) {
		var receipt antigravityBridgeReceipt
		if json.NewDecoder(r.Body).Decode(&receipt.WakeResult) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		receipt.accepted = eng.ReportJoinedHostWakeResult(r.Context(), receipt.WakeResult)
		if !receipt.accepted {
			w.WriteHeader(http.StatusNotFound)
		}
		reports <- receipt
	})
	mux.HandleFunc("/api/wake-owed", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID   uint64
			Host string
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		owed, err := eng.HostWakeOwed(r.Context(), q.ID, q.Host)
		if err != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"owed": owed})
	})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, release, err := eng.AuthenticateHost(r.Context(), r.Header.Get(hostauth.Header))
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		defer release()
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func pinAntigravityWakeHub(t *testing.T, hub *httptest.Server, profile, key string) {
	t.Helper()
	t.Setenv("DIBS_DIR", profile)
	t.Setenv("DIBS_ADDR", hub.URL)
	t.Setenv("DIBS_TRANSPORT", "https")
	if err := importHostCredential(profile, strings.NewReader(key)); err != nil {
		t.Fatalf("setup host import: %v", err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: hub.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(profile, "tls-ca.pem"), cert, 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitAntigravityBridge(t *testing.T, ctx context.Context, eng *engine.Engine, done <-chan error) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for len(eng.HostBridges()) == 0 {
		select {
		case <-tick.C:
		case err := <-done:
			t.Fatalf("host bridge ended before attaching: %v", err)
		case <-ctx.Done():
			t.Fatal("host bridge did not attach")
		}
	}
}

func waitAntigravityReceipt(
	t *testing.T, ctx context.Context, reports <-chan antigravityBridgeReceipt,
) antigravityBridgeReceipt {
	t.Helper()
	select {
	case result := <-reports:
		return result
	case <-ctx.Done():
		t.Fatal("the joined check-in did not cause a receipt from the destination bridge")
		return antigravityBridgeReceipt{}
	}
}

func antigravityWakeTool(
	t *testing.T, hub *httptest.Server, key, name string, args, meta map[string]any, refused bool,
) map[string]any {
	t.Helper()
	call, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args, "_meta": meta},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, hub.URL+"/mcp", bytes.NewReader(call))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(hostauth.Header, key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	resp, err := hub.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil ||
		resp.StatusCode != http.StatusOK || len(out.Result.Content) == 0 || out.Result.IsError != refused {
		t.Fatalf("setup %s unexpected outcome: %s result=%+v err=%v", name, resp.Status, out.Result, err)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out.Result.Content[0].Text), &result); err != nil {
		t.Fatalf("%s returned no tool data: %v", name, err)
	}
	return result
}

func TestJoinedAntigravityAttachDrainsEveryCheckedInSeat(t *testing.T) {
	const host = "antigravity-lab"
	const seats = maxConcurrentWakes + 2
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	eng := startupEngine(t, t.TempDir())
	key := enrollAntigravityFixture(t, eng, host)
	reports := make(chan antigravityBridgeReceipt, seats)
	hub := startAntigravityWakeHub(t, eng, reports)
	pinAntigravityWakeHub(t, hub, cliIPCProfile(t), key)
	cwd := t.TempDir()
	for i := range seats {
		name := fmt.Sprintf("joined-seat-%d", i)
		thread := fmt.Sprintf("019dfea4-5f0a-7e37-9bd3-%012d", i)
		recip := antigravityWakeTool(t, hub, key, "register", map[string]any{
			"name": name, "nonce": name + "-nonce", "kind": "persistent", "harness": antigravity.Client, "cwd": cwd,
		}, nil, false)
		antigravityWakeTool(t, hub, key, "check_in", map[string]any{"token": recip["token"]}, map[string]any{
			antigravity.BridgeMeta: true, antigravity.ConversationMeta: thread,
		}, false)
	}
	b := newWakeBridge(hub.URL, "fixture-joined-host", host, nil)
	b.antigravity = true
	started := make(chan struct{}, seats)
	release := make(chan struct{})
	b.verifyAntigravity = func(ctx context.Context, _, _ string) error {
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	go b.reporter(ctx)
	done := make(chan error, 1)
	go func() { done <- b.attachOnce(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("closing the joined fixture stream: %v", err)
		}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the attached bridge did not start any checks")
	}
	// Keep the first real local probe busy until the historical implementation
	// has had a chance to exhaust its slots and give up on the remaining seats.
	select {
	case dropped := <-reports:
		t.Fatalf("the bridge reported a seat without probing it: %+v", dropped)
	case <-time.After(350 * time.Millisecond):
	}
	close(release)
	for range seats {
		report := waitAntigravityReceipt(t, ctx, reports)
		if !report.accepted || !report.OK || report.Attestation == "" {
			t.Fatalf("a checked-in seat was lost during drain: %+v", report)
		}
	}
}
