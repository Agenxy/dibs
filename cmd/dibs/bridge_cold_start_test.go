// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

// A helper calling runBridge misses command startup and a mocked forward
// misses the harness timeout. This is the production CLI, on private pipes,
// with no live profile, harness lineage, service or notification contact.
func TestBridgeColdStartRecoversWithoutHarnessRestart(t *testing.T) {
	bin := buildProductionBridge(t)
	for _, method := range []string{"server/discover", "initialize"} {
		for _, outage := range []string{"missing-socket", "silent-listener", "late-reply"} {
			t.Run(method+"/"+outage, func(t *testing.T) {
				coldStartRecovery(t, bin, method, outage)
			})
		}
	}
}

// The bridge carries this test binary's own version, as an installed pair does.
// Unstamped, a release-stamped run reads it as an outdated client, and the
// daemon appends its upgrade notice to the instructions under test.
func buildProductionBridge(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "dibs")
	if out, err := procexec.Command(t.Context(), "go", "build",
		"-ldflags=-X github.com/agenxy/dibs/internal/build.Version="+build.Version, "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build production bridge: %v\n%s", err, out)
	}
	return bin
}

func coldStartRecovery(t *testing.T, bin, method, outage string) {
	t.Helper()
	dir := cliIPCProfile(t)
	writeJoinFixture(t, filepath.Join(dir, "local.secret"), strings.Repeat("a", 64))
	writeJoinFixture(t, filepath.Join(dir, "dibs.toml"), "[wake]\nsockets = false\n")
	addr := testport.Outage(t)
	testport.RequireOutageAddress(t, addr)
	eng := startupEngine(t, dir)
	handler := coldCatalogHandler(mcp.New(eng))
	ready := make(chan struct{})
	var release sync.Once
	var board *localTestServer
	if outage != "missing-socket" {
		board = newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil {
				t.Error("read silent-listener setup request:", err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if outage == "late-reply" {
				<-ready // deliberately send a late response after local fallback
				handler.ServeHTTP(w, r)
				return
			}
			select {
			case <-ready:
				handler.ServeHTTP(w, r)
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(func() { release.Do(func() { close(ready) }) })
	}
	b := newColdBridge(t, bin, dir, "http://"+addr)
	meta := map[string]any{}
	params := map[string]any{"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "cold-fixture", "version": "1"}}
	if method == "server/discover" {
		meta["io.modelcontextprotocol/protocolVersion"] = "2026-07-28"
		params = map[string]any{"_meta": meta}
	}
	start := time.Now()
	b.send(t, 1, method, params)
	first := b.reply(t, 1, 8*time.Second)
	if first["error"] != nil || first["result"] == nil {
		t.Fatalf("opening %s must succeed from the compiled surface while the board is down: %v", method, first)
	}
	t.Logf("%s/%s opening reply in %s", method, outage, time.Since(start))
	if method == "server/discover" && outage == "missing-socket" {
		replaceColdBridgeImage(t, bin)
	}
	b.send(t, 2, "tools/list", map[string]any{"_meta": meta})
	list := b.reply(t, 2, 8*time.Second)
	result, _ := list["result"].(map[string]any)
	if tools, _ := result["tools"].([]any); len(tools) == 0 {
		t.Fatalf("offline tools/list has no compiled tools: %v", list)
	}
	if method == "server/discover" && result["resultType"] != "complete" {
		t.Fatalf("modern offline result lost resultType: %v", result)
	}
	b.send(t, 9, "subscriptions/listen", map[string]any{
		"_meta":         meta,
		"notifications": map[string]any{"resourceSubscriptions": []string{"dibs://board"}},
	})
	// A mutating call has a fast failure, not a request saved for later.
	b.send(t, 3, "tools/call", map[string]any{"_meta": meta, "name": "register", "arguments": map[string]any{
		"name": "must-not-be-replayed", "nonce": "offline-write-fixture-7c934612f0f2", "description": "must never reach the board",
	}})
	if failed := b.reply(t, 3, 3*time.Second); failed["error"] == nil {
		t.Fatalf("offline write did not fail: %v", failed)
	}
	if method == "server/discover" && outage == "missing-socket" {
		log, err := os.ReadFile(b.stderrPath)
		if err != nil || !strings.Contains(string(log), "restored offline board discovery after bridge upgrade") {
			t.Fatalf("setup: new image did not actually restore the pending discovery: %v %s", err, log)
		}
	}
	var peer *coldBridge
	if method == "server/discover" && outage == "missing-socket" {
		peer = newColdBridge(t, bin, dir, "http://"+addr)
		peer.send(t, 1, method, params)
		if reply := peer.reply(t, 1, 8*time.Second); reply["result"] == nil {
			t.Fatalf("second offline bridge failed: %v", reply)
		}
		// Outlast the retired stream's ten-second grace. Keeping just the
		// next tool call working would miss the silently abandoned listen.
		time.Sleep(11 * time.Second)
	}
	answeredAt := time.Now()
	if outage == "missing-socket" {
		board = newLocalTestServer(t, dir, handler)
	} else {
		release.Do(func() { close(ready) })
	}
	b.awaitBoard(t, method, params)
	if outage == "late-reply" && time.Since(answeredAt) > time.Second {
		t.Fatalf("healthy board recovery took %s after responses resumed, want <=1s", time.Since(answeredAt))
	}
	if peer != nil {
		peer.awaitBoard(t, method, params)
		peer.send(t, 2, "tools/call", map[string]any{"_meta": meta, "name": "register", "arguments": map[string]any{
			"name": "cold-peer", "nonce": "peer-fixture-93d8fc87a40e", "description": "concurrent recovery peer",
		}})
		coldToolValue(t, peer.reply(t, 2, 8*time.Second))
	}
	b.note(t, "notifications/tools/list_changed", 8*time.Second)
	b.note(t, "notifications/resources/list_changed", 8*time.Second)
	ack := b.note(t, "notifications/subscriptions/acknowledged", 8*time.Second)
	ackParams, _ := ack["params"].(map[string]any)
	ackMeta, _ := ackParams["_meta"].(map[string]any)
	if ackMeta["io.modelcontextprotocol/subscriptionId"] != float64(9) {
		t.Fatalf("subscription was not the caller's original request: %v", ack)
	}
	// The original process and pipes must now register and read its own mail.
	b.send(t, 4, "tools/call", map[string]any{"_meta": meta, "name": "register", "arguments": map[string]any{
		"name": "cold-recipient", "nonce": "online-fixture-b5f8c4a8c2d7", "description": "cold startup recipient",
	}})
	registered := coldToolValue(t, b.reply(t, 4, 8*time.Second))
	token, _ := registered["token"].(string)
	if token == "" {
		t.Fatalf("same bridge did not register when the board returned: %v", registered)
	}
	if outage == "late-reply" && time.Since(answeredAt) > time.Second {
		t.Fatalf("tool calls stayed unavailable %s after the board became healthy, want <=1s", time.Since(answeredAt))
	}
	b.send(t, 5, "tools/call", map[string]any{"_meta": meta, "name": "send", "arguments": map[string]any{
		"token": token, "to": "cold-recipient", "type": "notify", "body": "same-process recovery",
	}})
	coldToolValue(t, b.reply(t, 5, 8*time.Second))
	b.send(t, 6, "tools/call", map[string]any{"_meta": meta, "name": "inbox", "arguments": map[string]any{"token": token}})
	mail := coldToolValue(t, b.reply(t, 6, 8*time.Second))
	encoded, err := json.Marshal(mail)
	if err != nil || !strings.Contains(string(encoded), "same-process recovery") {
		t.Fatalf("same bridge could not read its mail: %v (%v)", mail, err)
	}
	b.send(t, 7, "tools/call", map[string]any{"_meta": meta, "name": "check_in", "arguments": map[string]any{"token": token}})
	boardState, err := json.Marshal(coldToolValue(t, b.reply(t, 7, 8*time.Second)))
	if err != nil || strings.Contains(string(boardState), "must-not-be-replayed") {
		t.Fatalf("failed write was replayed after recovery: %s (%v)", boardState, err)
	}
	// Reader enforces one reply per id, including any late handshake reply.
	b.send(t, 8, method, params)
	reply := b.reply(t, 8, 8*time.Second)
	if reply["error"] != nil {
		t.Fatalf("rediscovery failed after recovery: %v", reply)
	}
	actual, _ := reply["result"].(map[string]any)
	if actual["instructions"] != "authoritative fixture board instructions" {
		t.Fatalf("next discovery retained compiled instructions: %v", actual)
	}
	b.send(t, 10, "tools/list", map[string]any{"_meta": meta})
	actualList, err := json.Marshal(b.reply(t, 10, 8*time.Second))
	if err != nil || !strings.Contains(string(actualList), "board_only_fixture_tool") {
		t.Fatalf("next tools/list retained compiled catalog: %s (%v)", actualList, err)
	}
	b.send(t, 15, "resources/list", map[string]any{"_meta": meta})
	actualResources, err := json.Marshal(b.reply(t, 15, 8*time.Second))
	if err != nil || !strings.Contains(string(actualResources), "board_only_fixture_resource") {
		t.Fatalf("next resources/list retained compiled descriptors: %s (%v)", actualResources, err)
	}
	if outage == "missing-socket" {
		board.Close()
		b.send(t, 12, "tools/list", map[string]any{"_meta": meta})
		secondOpening := b.reply(t, 12, 8*time.Second)
		result, _ := secondOpening["result"].(map[string]any)
		state, _ := result["_meta"].(map[string]any)
		if state["com.dibs/bootstrap"] != true {
			t.Fatalf("a second outage broke the same process: %v", secondOpening)
		}
		b.send(t, 13, "tools/call", map[string]any{"_meta": meta, "name": "inbox", "arguments": map[string]any{"token": token}})
		if reply := b.reply(t, 13, 3*time.Second); reply["error"] == nil {
			t.Fatalf("second offline tool call did not fail: %v", reply)
		}
		newLocalTestServer(t, dir, handler)
		b.awaitBoard(t, method, params)
		b.send(t, 14, "tools/call", map[string]any{"_meta": meta, "name": "inbox", "arguments": map[string]any{"token": token}})
		coldToolValue(t, b.reply(t, 14, 8*time.Second))
	}
}

func replaceColdBridgeImage(t *testing.T, binary string) {
	t.Helper()
	old, err := os.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Close() }()
	next, err := os.CreateTemp(filepath.Dir(binary), "dibs-next-")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(next, old); err != nil {
		t.Fatal(err)
	}
	if err := next.Chmod(0o755); err != nil {
		t.Fatal(err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next.Name(), binary); err != nil {
		t.Fatal(err)
	}
}

// Keep real engine/dispatch behaviour, but make the served build's static
// surface distinguishable from the bridge's. A copied local catalog cannot
// accidentally satisfy this assertion.
func coldCatalogHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if !startupRequest(body) {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		var reply map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			http.Error(w, "invalid fixture daemon response", http.StatusInternalServerError)
			return
		}
		if result, ok := reply["result"].(map[string]any); ok {
			switch methodOf(body) {
			case "tools/list":
				tools, _ := result["tools"].([]any)
				result["tools"] = append(tools, map[string]any{"name": "board_only_fixture_tool", "inputSchema": map[string]any{"type": "object"}})
			case "resources/list":
				resources, _ := result["resources"].([]any)
				result["resources"] = append(resources, map[string]any{"uri": "dibs://board_only_fixture_resource", "name": "board_only_fixture_resource"})
			case "server/discover", "initialize":
				result["instructions"] = "authoritative fixture board instructions"
			}
		}
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		_ = json.NewEncoder(w).Encode(reply)
	})
}

func (b *coldBridge) awaitBoard(t *testing.T, method string, params map[string]any) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		id := b.probeID
		b.probeID++
		b.send(t, id, method, params)
		reply := b.reply(t, id, 8*time.Second)
		result, _ := reply["result"].(map[string]any)
		meta, _ := result["_meta"].(map[string]any)
		if result != nil && meta["com.dibs/bootstrap"] != true {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("board recovery probe never completed: %v", reply)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type coldBridge struct {
	in         io.WriteCloser
	replies    <-chan map[string]any
	seen       map[float64]bool
	notes      []map[string]any
	probeID    int
	stderrPath string
	pid        int
}

func newColdBridge(t *testing.T, bin, dir, address string) *coldBridge {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := procexec.Command(ctx, bin, "mcp-stdio")
	cmd.Dir = dir
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(key, "DIBS_") || strings.HasPrefix(key, "CODEX_") || strings.HasPrefix(key, "CLAUDE_") ||
			strings.HasPrefix(key, "XDG_") || key == "HOME" || key == "USERPROFILE" {
			continue
		}
		cmd.Env = append(cmd.Env, value)
	}
	transport := "local"
	if strings.HasPrefix(address, "https://") {
		transport = "https"
	}
	cmd.Env = append(cmd.Env, "HOME="+dir, "USERPROFILE="+dir, "DIBS_DIR="+dir,
		"DIBS_ADDR="+address, "DIBS_TRANSPORT="+transport, "DIBS_NOTIFY=off", "DIBS_CLAUDE_CHANNEL=off",
		"CODEX_HOME="+filepath.Join(dir, "codex"))
	log, err := os.Create(filepath.Join(dir, "bridge.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = log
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
	done := make(chan error, 1)
	replies := make(chan map[string]any, 64)
	go func() {
		defer close(replies)
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 64<<10), 16<<20)
		for scanner.Scan() {
			var reply map[string]any
			if json.Unmarshal(scanner.Bytes(), &reply) != nil {
				return
			}
			select {
			case replies <- reply:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = in.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("bridge exited on EOF with error: %v", err)
			}
		case <-time.After(4 * time.Second):
			cancel()
			if err := <-done; err != nil {
				t.Logf("forced bridge cleanup: %v", err)
			}
			t.Error("bridge did not exit on EOF")
		}
		cancel()
		_ = log.Close()
		if t.Failed() {
			body, _ := os.ReadFile(log.Name())
			t.Logf("bridge stderr: %s", body)
		}
	})
	return &coldBridge{in: in, replies: replies, seen: map[float64]bool{}, probeID: 100, stderrPath: log.Name(), pid: cmd.Process.Pid}
}

func (b *coldBridge) send(t *testing.T, id int, method string, params map[string]any) {
	t.Helper()
	if err := json.NewEncoder(b.in).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		t.Fatal(err)
	}
}

func (b *coldBridge) reply(t *testing.T, id int, limit time.Duration) map[string]any {
	t.Helper()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		select {
		case reply, ok := <-b.replies:
			if !ok {
				t.Fatal("production bridge closed stdout")
			}
			got, isReply := reply["id"].(float64)
			if !isReply {
				b.notes = append(b.notes, reply)
				continue
			}
			if b.seen[got] {
				t.Fatalf("duplicate response for id %v: %v", got, reply)
			}
			b.seen[got] = true
			if got != float64(id) {
				t.Fatalf("reply id %v, want %d: %v", got, id, reply)
			}
			return reply
		case <-timer.C:
			t.Fatalf("no response for id %s within %s; harness cannot keep this server", strconv.Itoa(id), limit)
			return nil
		}
	}
}

func (b *coldBridge) note(t *testing.T, method string, limit time.Duration) map[string]any {
	t.Helper()
	for i, note := range b.notes {
		if note["method"] == method {
			b.notes = append(b.notes[:i], b.notes[i+1:]...)
			return note
		}
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for {
		select {
		case note, ok := <-b.replies:
			if !ok {
				t.Fatal("bridge closed before subscription notification")
			}
			if note["id"] != nil {
				t.Fatalf("unexpected or duplicate reply while awaiting %s: %v", method, note)
			}
			if note["method"] == method {
				return note
			}
			b.notes = append(b.notes, note)
		case <-timer.C:
			t.Fatalf("missing %s from the same recovered bridge", method)
			return nil
		}
	}
}

func coldToolValue(t *testing.T, reply map[string]any) map[string]any {
	t.Helper()
	result, _ := reply["result"].(map[string]any)
	content, _ := result["content"].([]any)
	if reply["error"] != nil || result["isError"] == true || len(content) == 0 {
		t.Fatalf("tool call failed: %v", reply)
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	var value map[string]any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("tool result is not JSON: %v %q", err, text)
	}
	return value
}
