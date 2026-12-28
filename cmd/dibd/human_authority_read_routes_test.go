// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/invites"
	"github.com/agenxy/dibs/internal/logs"
)

func TestHumanAuthorityProtectedReadRoutePayloads(t *testing.T) {
	const (
		origin     = "https://observer.fixture.invalid"
		repo       = "/fixture/matching-project"
		senderName = "fixture-observer-sender"
	)
	eng, blobs, handler := protectedBrowserPrivateFixture(t, func(mux *http.ServeMux) {
		registerGuestStatus(mux, invites.NewPublicEndpoint(invites.EndpointInfo{
			URL: origin, Mode: "tls", Stability: "stable",
		}))
		registerTransferStatus(mux, publicConfig{URL: origin, Mode: "tls"})
	})
	eng.SetMatchStatus(engine.MatchStatus{Phase: engine.MatchReady, Repo: repo, Files: 19, Commits: 7})

	t.Setenv("DIBS_NOTIFY", "off")
	human, _, err := eng.HumanAgent(t.Context())
	if err != nil || human == "" {
		t.Fatal("fixture could not create the board's human identity:", err)
	}
	markers := seedObserverPrivateMail(t, eng, senderName)
	for _, tc := range []struct{ path, key, want string }{
		{"/api/board", "agents", senderName},
		{"/api/traffic", "traffic", `"question":1`},
		{"/api/matching", "repo", repo},
		{"/api/guest-status", "public_origin", origin},
		{"/api/transfer-status", "public_origin", origin},
		{"/api/me", "agent", human},
	} {
		t.Run(tc.path, func(t *testing.T) {
			beforeReads := blobs.reads.Load()
			res := authorityReadRoute(t, handler, http.MethodGet, tc.path)
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || res.Code != http.StatusOK ||
				!bytes.Contains(payload[tc.key], []byte(tc.want)) {
				t.Fatalf("expected successful populated %q response, got HTTP %d", tc.key, res.Code)
			}
			for kind, marker := range markers {
				if bytes.Contains(res.Body.Bytes(), []byte(marker)) {
					t.Errorf("observer response exposes fixture %s", kind)
				}
			}
			if blobs.reads.Load() != beforeReads {
				t.Error("observer route read attachment bytes from storage")
			}
		})
	}
}

func seedObserverPrivateMail(t *testing.T, eng *engine.Engine, sender string) map[string]string {
	t.Helper()
	const (
		message  = "observer-fixture-private-body-7e029f"
		outcome  = "observer-fixture-private-outcome-dde3f1"
		filename = "observer-fixture-private-name-09e714.txt"
		content  = "observer-fixture-private-bytes-410eae"
		nonce    = "observer-fixture-private-nonce-d97fa5"
	)
	ctx := t.Context()
	row, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: sender, Nonce: nonce})
	token, _ := row["token"].(string)
	if err != nil || token == "" {
		t.Fatal("fixture failed to register the sender:", err)
	}
	reader, err := eng.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "fixture-observer-reader", Nonce: "fixture-observer-reader-nonce",
	})
	readerID, _ := reader["agent_id"].(string)
	readerToken, _ := reader["token"].(string)
	if err != nil || readerID == "" || readerToken == "" {
		t.Fatal("fixture failed to register the reader:", err)
	}
	stored, err := eng.PutBlob(ctx, token, []byte(content), "", "text/plain")
	id, _ := stored["blob"].(string)
	if err != nil || id == "" {
		t.Fatal("fixture failed to store its attachment:", err)
	}
	out, err := eng.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: token, To: readerID,
		MsgType: core.MsgQuestion, Body: message,
		// A durable blob has bytes while a fileref carries a sender-supplied name.
		Attachments: []core.Attachment{{Blob: id}, {Path: "/fixture/" + filename}},
	})
	serial, _ := out["msg_serial"].(uint64)
	if err != nil || serial == 0 {
		t.Fatal("fixture failed to send private mail:", err)
	}
	_, err = eng.Do(ctx, &core.Op{
		Kind: core.OpRespond, Token: readerToken, MsgSerial: serial, Disposition: "answer", Body: outcome,
	})
	if err != nil {
		t.Fatal("fixture failed to answer the question:", err)
	}
	all, err := eng.AllMessages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	messages := all["messages"].([]*core.Message)
	index := slices.IndexFunc(messages, func(m *core.Message) bool { return m.Serial == serial })
	if index < 0 {
		t.Fatal("fixture question is missing")
	}
	m := messages[index]
	if m.Body != message || m.Response != outcome || len(m.Attachments) != 2 ||
		m.Attachments[1].Path != "/fixture/"+filename {
		t.Fatal("fixture mail is missing its body, outcome or attachment name")
	}
	file, err := eng.MessageAttachment(ctx, serial, 0, false)
	if err != nil || string(file.Data) != content {
		t.Fatal("fixture mail is missing its attachment contents:", err)
	}
	return map[string]string{
		"mail body": message, "private outcome": outcome, "attachment name": filename, "attachment content": content,
		"attachment content (base64)": base64.StdEncoding.EncodeToString([]byte(content)),
		"attachment handle":           id, "agent token": token, "recovery nonce": nonce,
	}
}

func TestHumanAuthorityProtectedLogsRefuseAdministration(t *testing.T) {
	const marker = "fixture live log record"
	ring := logs.NewRing(2)
	slog.New(logs.NewHandler(slog.NewTextHandler(io.Discard, nil), ring)).Info(marker)
	if entries := ring.Tail(1); len(entries) != 1 || entries[0].Msg != marker {
		t.Fatal("fixture log record was not captured")
	}
	_, _, handler := protectedBrowserPrivateFixture(t, func(mux *http.ServeMux) {
		registerLogsAPI(mux, ring)
	})
	// The legacy exact-path registration has no method qualifier.
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			res := authorityReadRoute(t, handler, method, "/api/logs?n=1")
			var refusal struct{ Code, Hint string }
			if res.Code != http.StatusForbidden || res.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(res.Body.Bytes(), &refusal) != nil ||
				refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" {
				t.Errorf("expected noncacheable Administration refusal with a hint, got HTTP %d, code %q", res.Code, refusal.Code)
			}
			if bytes.Contains(res.Body.Bytes(), []byte(marker)) {
				t.Error("request returned the fixture log record")
			}
		})
	}
}

func authorityReadRoute(t *testing.T, handler http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("X-Dibs-Local", "fixture-secret")
	req.Header.Set("X-Dibs-Admin", "fixture-password")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}
