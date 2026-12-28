// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/mcp"
)

const (
	outcomePrivateLabel    = "PRIVATE-MILESTONE-outcome-fixture"
	outcomePrivateArtifact = "https://fixture.invalid/PRIVATE-ARTIFACT-outcome-fixture.pdf"
)

// Three unrelated agents on an isolated OFF board. The third registers
// through an actual TLS/host-credential gate, not a forged host context.
// The checks inspect the complete RPC result, including panel _meta.
func TestHumanAuthorityPrivateOutcomesStayWithinAgentPair(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			f := newOutcomeVisibilityFixture(t, version)
			asker, worker := f.register("outcome-asker", false), f.register("outcome-worker", false)
			outsider := f.register("outcome-outsider", true)
			feed := f.listen(outsider)
			sent := f.tool(false, "send", map[string]any{
				"token": asker, "to": "outcome-worker", "type": "request", "body": "PRIVATE-BODY-outcome-fixture",
				"milestones": []string{outcomePrivateLabel},
			})
			serial := outcomePayload(t, sent)["msg_serial"]
			if serial == nil {
				t.Fatal("fixture send returned no serial")
			}
			f.tool(false, "respond", map[string]any{"token": worker, "msg_serial": serial, "disposition": "approve"})
			f.tool(false, "respond", map[string]any{
				"token": worker, "msg_serial": serial, "disposition": "progress", "milestone": 1,
				"deliverable": outcomePrivateArtifact,
			})
			f.tool(false, "respond", map[string]any{
				"token": worker, "msg_serial": serial, "disposition": "done", "deliverable": outcomePrivateArtifact,
			})
			for _, tool := range []string{"events_since", "await_events", "board"} {
				t.Run(tool, func(t *testing.T) {
					sub := *f
					sub.t = t
					args := map[string]any{"token": asker}
					if tool == "board" {
						args["view"] = "activity"
					} else {
						args["since_serial"] = 0
					}
					if tool == "await_events" {
						args["timeout_s"] = 0
					}
					positive := sub.tool(false, tool, args)
					if tool == "board" {
						raw, err := json.Marshal(positive)
						if err != nil || !bytes.Contains(raw, []byte("message.done")) {
							t.Fatal("sender board lacks its own outcome event; setup is not qualified")
						}
					}
					requireOutcomeVisibility(t, positive, tool != "board")
					args["token"] = outsider
					requireOutcomeVisibility(t, sub.tool(true, tool, args), false)
				})
			}
			resource := f.rpc(true, "resources/read", map[string]any{
				"uri": "dibs://board", "_meta": map[string]any{"com.dibs/token": outsider},
			})
			requireOutcomeVisibility(t, resource, false)
			bookend := outcomePayload(t, f.tool(true, "send", map[string]any{
				"token": outsider, "to": "outcome-outsider", "type": "notify", "body": "public fixture bookend",
			}))["msg_serial"]
			serialNumber, ok := bookend.(float64)
			if !ok || serialNumber == 0 {
				t.Fatal("joined feed bookend was not sent")
			}
			f.checkFeedThrough(feed, serialNumber)
		})
	}
}

type outcomeVisibilityFixture struct {
	t       *testing.T
	server  *httptest.Server
	version string
	host    string
}

func newOutcomeVisibilityFixture(t *testing.T, version string) *outcomeVisibilityFixture {
	t.Helper()
	isolateAuthorityContractHome(t)
	t.Setenv("DIBS_NOTIFY", "off")
	eng, _ := testEngine(t, noHubHumanScreen{t: t})
	gate := newAuthGate("outcome-fixture-secret", filepath.Join(t.TempDir(), "admin.hash"), "127.0.0.1:4777")
	gate.hostCredentials = eng
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.New(eng))
	registerHostIdentityAPI(mux, eng.NodeID())
	server := httptest.NewTLSServer(gate.wrap(mux))
	t.Cleanup(server.Close)
	issued, err := eng.HostCredentialByHuman(t.Context(), "add", "identity-host", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	host, ok := issued["credential"].(string)
	if !ok || host == "" {
		t.Fatal("fixture host issuance returned no credential")
	}
	checkJoinedHostIdentity(t, server, http.MethodGet, host, http.StatusOK, eng.NodeID())
	return &outcomeVisibilityFixture{t: t, server: server, version: version, host: host}
}

func (f *outcomeVisibilityFixture) register(name string, joined bool) string {
	f.t.Helper()
	registered := outcomePayload(f.t, f.tool(joined, "register", map[string]any{"name": name, "nonce": name + "-fixture-nonce"}))
	token, ok := registered["token"].(string)
	if !ok || token == "" {
		f.t.Fatal("fixture registration returned no token")
	}
	f.tool(joined, "check_in", map[string]any{"token": token})
	return token
}

func (f *outcomeVisibilityFixture) tool(joined bool, name string, args map[string]any) map[string]any {
	f.t.Helper()
	return f.rpc(joined, "tools/call", map[string]any{"name": name, "arguments": args})
}

func (f *outcomeVisibilityFixture) rpc(joined bool, method string, params map[string]any) map[string]any {
	f.t.Helper()
	req := f.request(joined, method, params)
	resp, err := f.server.Client().Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		f.t.Fatal(err)
	}
	result, ok := out["result"].(map[string]any)
	if resp.StatusCode != http.StatusOK || out["error"] != nil || !ok || result["isError"] == true {
		f.t.Fatalf("fixture %s did not succeed: HTTP%d %v", method, resp.StatusCode, out)
	}
	return result
}

func (f *outcomeVisibilityFixture) request(joined bool, method string, params map[string]any) *http.Request {
	f.t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		f.t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.server.URL+"/mcp", bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", f.version)
	if joined {
		req.Header.Set(hostauth.Header, f.host)
	} else {
		req.Header.Set("X-Dibs-Local", "outcome-fixture-secret")
	}
	return req
}

func (f *outcomeVisibilityFixture) listen(token string) *bufio.Scanner {
	f.t.Helper()
	req := f.request(true, "subscriptions/listen", map[string]any{
		"_meta":         map[string]any{"com.dibs/token": token},
		"notifications": map[string]any{"resourceSubscriptions": []string{"dibs://board", "dibs://inbox"}},
	})
	ctx, cancel := context.WithTimeout(req.Context(), 8*time.Second)
	f.t.Cleanup(cancel)
	req = req.WithContext(ctx)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := f.server.Client().Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		f.t.Fatal("fixture did not reach joined SSE resource stream")
	}
	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 4096), 1<<20)
	if !scan.Scan() || !strings.Contains(scan.Text(), "notifications/subscriptions/acknowledged") {
		f.t.Fatalf("joined feed was not acknowledged: %v", scan.Err())
	}
	return scan
}

func (f *outcomeVisibilityFixture) checkFeedThrough(scan *bufio.Scanner, serial float64) {
	f.t.Helper()
	for scan.Scan() {
		line := scan.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			f.t.Fatal(err)
		}
		requireOutcomeVisibility(f.t, frame, false)
		params, _ := frame["params"].(map[string]any)
		meta, _ := params["_meta"].(map[string]any)
		if at, _ := meta[mcp.SerialMetaKey].(float64); at >= serial && params["uri"] == "dibs://inbox" {
			return
		}
	}
	f.t.Fatalf("joined feed never reached its own post-outcome bookend: %v", scan.Err())
}

func outcomePayload(t *testing.T, result map[string]any) map[string]any {
	t.Helper()
	content, ok := result["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatal("fixture tool returned no content")
	}
	block, ok := content[0].(map[string]any)
	if !ok {
		t.Fatal("fixture tool returned malformed content")
	}
	raw, _ := block["text"].(string)
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func requireOutcomeVisibility(t *testing.T, result map[string]any, want bool) {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{outcomePrivateLabel, outcomePrivateArtifact} {
		if strings.Contains(string(raw), marker) != want {
			t.Errorf("outcome marker visible=%v, want %v: %s", !want, want, marker)
		}
	}
}
