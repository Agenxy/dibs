// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanauthoritytest"
	"github.com/agenxy/dibs/internal/web"
)

func TestHumanAuthorityRevalidatesOpenBoardStream(t *testing.T) {
	for _, tc := range []struct {
		name    string
		protect bool
	}{
		{"still off", false},
		{"turns on after opening", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateAuthorityContractHome(t)
			t.Setenv("DIBS_NOTIFY", "off")
			eng, _ := testEngine(t, noHubHumanScreen{t: t})
			ui, err := web.New(eng)
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			ui.Register(mux)
			gate := newAuthGate("stream-fixture", "", "127.0.0.1:4777")
			gate.hostCredentials = eng
			const cookie = "open-stream-old-session"
			gate.sessions[cookie] = boardSession{exp: time.Now().Add(time.Hour)}
			protected := humanauthoritytest.NewEngine(core.NewState("test", core.DefaultLimits()), nil, nil,
				core.HumanAuthorityPolicy{Protected: true, BoardID: "test", Generation: 1})
			handler := gate.wrap(mux)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(&boardOpeningFlush{ResponseWriter: w, afterSnapshot: func() {
					if tc.protect {
						// Swap only the admission source on the stream's own goroutine.
						// The board, subscriber, request and valid cookie remain live.
						gate.hostCredentials = protected
					}
				}}, r)
			}))
			t.Cleanup(server.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: gate.sessionCookieName(), Value: cookie})
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
				t.Fatalf("legacy cookie did not open the OFF stream, HTTP %d", res.StatusCode)
			}
			scan := bufio.NewScanner(res.Body)
			if !scan.Scan() || !strings.HasPrefix(scan.Text(), "id: ") {
				t.Fatalf("stream did not deliver its initial board snapshot: %v", scan.Err())
			}

			const deliverable = "https://fixture.invalid/private-stream-outcome"
			sendBoardStreamOutcome(t, ctx, eng, deliverable)
			for scan.Scan() {
				if !strings.HasPrefix(scan.Text(), "data: ") || !strings.Contains(scan.Text(), deliverable) {
					continue
				}
				if tc.protect {
					t.Fatal("open board stream delivered a private outcome after protection turned on")
				}
				return
			}
			if err := scan.Err(); err != nil {
				t.Fatalf("stream did not close cleanly: %v", err)
			}
			if !tc.protect {
				t.Fatal("stream closed without delivering the outcome while protection stayed off")
			}
		})
	}
}

type boardOpeningFlush struct {
	http.ResponseWriter
	afterSnapshot func()
}

func (w *boardOpeningFlush) Flush() {
	if w.afterSnapshot != nil {
		w.afterSnapshot()
		w.afterSnapshot = nil
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func sendBoardStreamOutcome(t *testing.T, ctx context.Context, eng *engine.Engine, deliverable string) {
	t.Helper()
	do := func(op *core.Op) core.Result {
		t.Helper()
		out, err := eng.Do(ctx, op)
		if err != nil {
			t.Fatalf("fixture operation %s: %v", op.Kind, err)
		}
		return out
	}
	register := func(name string) string {
		t.Helper()
		row := do(&core.Op{Kind: core.OpRegister, Name: name, Nonce: name + "-fixture-nonce"})
		token, _ := row["token"].(string)
		if token == "" {
			t.Fatal("fixture registration returned no token")
		}
		return token
	}
	asker, worker := register("stream-asker"), register("stream-worker")
	request := do(&core.Op{
		Kind: core.OpSendMessage, Token: asker, To: "stream-worker", MsgType: core.MsgRequest, Body: "fixture work",
	})
	serial, _ := request["msg_serial"].(uint64)
	if serial == 0 {
		t.Fatal("fixture request was not recorded")
	}
	done := do(&core.Op{Kind: core.OpRespond, Token: worker, MsgSerial: serial, Disposition: "done", Deliverable: deliverable})
	if done["state"] != core.MsgStateDone {
		t.Fatal("fixture outcome was not recorded")
	}
}
