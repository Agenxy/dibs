// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/web"
)

// A classification witness, not a privacy guarantee: OFF permits an old
// cookie to see private outcome metadata. It enters through the real gate,
// engine operations and web routes; no event is injected into the web log.
// Protected policy must therefore not classify these payloads as observers.
func TestHumanAuthorityBoardPayloadIncludesPrivateOutcome(t *testing.T) {
	isolateAuthorityContractHome(t)
	t.Setenv("DIBS_NOTIFY", "off")
	e, _ := testEngine(t, noHubHumanScreen{t: t})
	ui, err := web.New(e)
	if err != nil {
		t.Fatal(err)
	}
	gate := newAuthGate("payload-fixture-secret", filepath.Join(t.TempDir(), "admin.hash"), "127.0.0.1:4777")
	gate.hostCredentials = e
	const cookie = "payload-fixture-old-session"
	gate.sessions[cookie] = boardSession{exp: time.Now().Add(time.Hour), page: "not-sent-by-observer"}
	mux := http.NewServeMux()
	ui.Register(mux)
	server := httptest.NewServer(gate.wrap(mux))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	get := func(route string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+route, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: gate.sessionCookieName(), Value: cookie})
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			t.Fatalf("OFF fixture cookie did not reach %s: %s", route, resp.Status)
		}
		return resp
	}
	stream := get("/events")
	defer func() { _ = stream.Body.Close() }()
	if stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal("fixture did not enter SSE")
	}
	do := func(op *core.Op) core.Result {
		t.Helper()
		out, err := e.Do(ctx, op)
		if err != nil {
			t.Fatalf("fixture operation %s: %v", op.Kind, err)
		}
		return out
	}
	register := func(name string) string {
		t.Helper()
		r := do(&core.Op{Kind: core.OpRegister, Name: name, Nonce: name + "-fixture-nonce"})
		token, ok := r["token"].(string)
		if !ok || token == "" {
			t.Fatal("fixture registration returned no token")
		}
		do(&core.Op{Kind: core.OpAckBoard, Token: token, MailboxPage: true})
		return token
	}
	asker, worker := register("payload-asker"), register("payload-worker")
	const privateBody = "PRIVATE-MAIL-BODY-payload-fixture"
	const privateOutcome = "https://fixture.invalid/private/PRIVATE-DELIVERABLE-payload-fixture.pdf"
	sent := do(&core.Op{Kind: core.OpSendMessage, Token: asker, To: "payload-worker", MsgType: core.MsgRequest, Body: privateBody})
	serial, ok := sent["msg_serial"].(uint64)
	if !ok || serial == 0 {
		t.Fatal("fixture did not send its request")
	}
	do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: serial, Disposition: "done", Deliverable: privateOutcome})
	scan := bufio.NewScanner(stream.Body)
	scan.Buffer(make([]byte, 4096), 1<<20)
	seen := false
	for scan.Scan() {
		line := scan.Text()
		if strings.Contains(line, privateBody) {
			t.Error("SSE unexpectedly included the mail body too")
		}
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, privateOutcome) && strings.Contains(line, "message.done") {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatalf("classification witness did not observe the private outcome in SSE: %v", scan.Err())
	}
	page := get("/")
	defer func() { _ = page.Body.Close() }()
	body, err := io.ReadAll(page.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), privateOutcome) || !strings.Contains(string(body), "message.done") {
		t.Error("HTML classification witness did not include the same private outcome")
	}
	if strings.Contains(string(body), privateBody) {
		t.Error("HTML unexpectedly included the mail body too")
	}
}
