// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanauthoritytest"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/web"
)

type browserAuthorityBlobs struct {
	engine.Store
	reads atomic.Int32
}

func (s *browserAuthorityBlobs) Read(id string) ([]byte, error) {
	s.reads.Add(1)
	return s.Store.Read(id)
}

func protectedBrowserPrivateFixture(t *testing.T, register ...func(*http.ServeMux)) (*engine.Engine, *browserAuthorityBlobs, http.Handler) {
	t.Helper()
	return protectedBrowserFixtureWithHistory(t, nil, register...)
}

func protectedBrowserFixtureWithHistory(t *testing.T, seed func(*engine.Engine), register ...func(*http.ServeMux)) (*engine.Engine, *browserAuthorityBlobs, http.Handler) {
	t.Helper()
	isolateAuthorityContractHome(t)
	useFastRequestPasswordHash(t)
	dir := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	const boardID = "fixture-private-browser"
	log, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), boardID, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	blobs, err := blobstore.New(dir, box)
	if err != nil {
		t.Fatal(err)
	}
	store := &browserAuthorityBlobs{Store: blobs}
	state := core.NewState(boardID, core.DefaultLimits())
	var history []core.Event
	if seed != nil {
		// Historical human comments must be written through the real OFF-mode
		// ingress before the protected process replays them.
		t.Setenv("DIBS_NOTIFY", "off")
		func() {
			legacy := engine.New(state, log, nil)
			legacy.SetBlobs(store)
			legacy.SetHumanNotifier(noHubHumanScreen{t: t})
			ctx, cancel := context.WithCancel(t.Context())
			go legacy.Run(ctx)
			defer func() { cancel(); <-legacy.Done() }()
			seed(legacy)
		}()
		state = core.NewState(boardID, core.DefaultLimits())
		log.OnEvents = func(events []core.Event) { history = append(history, events...) }
		_, err := log.Replay(state)
		log.OnEvents = nil
		if err != nil {
			t.Fatal("replay browser fixture history:", err)
		}
	}
	eng := humanauthoritytest.NewEngine(state, log, nil,
		core.HumanAuthorityPolicy{Protected: true, BoardID: boardID, Generation: 1}, history)
	eng.SetBlobs(store)
	eng.SetHumanNotifier(noHubHumanScreen{t: t})
	ctx, cancel := context.WithCancel(t.Context())
	go eng.Run(ctx)
	t.Cleanup(func() { cancel(); <-eng.Done() })

	hash, err := requestPasswordHash("fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	password := filepath.Join(dir, "admin.hash")
	if err := os.WriteFile(password, []byte(hash), 0o600); err != nil {
		t.Fatal(err)
	}
	gate := newAuthGate("fixture-secret", password, "127.0.0.1:4777")
	gate.hostCredentials = eng
	ui, err := web.New(eng)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	ui.Register(mux)
	for _, routes := range register {
		routes(mux)
	}
	return eng, store, gate.wrap(mux)
}

func seedPrivateBrowserMail(t *testing.T, eng *engine.Engine, message, attachment string) uint64 {
	t.Helper()
	ctx := t.Context()
	register := func(name string) core.Result {
		t.Helper()
		row, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: name, Nonce: name + "-nonce"})
		if err != nil || row["agent_id"] == nil || row["token"] == nil {
			t.Fatal("fixture failed to register:", err)
		}
		return row
	}
	sender, recipient := register("fixture-browser-sender"), register("fixture-browser-recipient")
	token := sender["token"].(string)
	blob, err := eng.PutBlob(ctx, token, []byte(attachment), "", "text/plain")
	id, ok := blob["blob"].(string)
	if err != nil || !ok {
		t.Fatal("fixture failed to store its attachment:", err)
	}
	out, err := eng.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: token, To: recipient["agent_id"].(string),
		MsgType: core.MsgNotify, Body: message, Attachments: []core.Attachment{{Blob: id}},
	})
	serial, ok := out["msg_serial"].(uint64)
	if err != nil || !ok || serial == 0 {
		t.Fatal("fixture failed to send its private message:", err)
	}
	return serial
}

func TestHumanAuthorityProtectedBrowserPrivatePrework(t *testing.T) {
	eng, blobs, handler := protectedBrowserPrivateFixture(t)
	const message, attachment = "fixture private message", "fixture private attachment"
	serial := seedPrivateBrowserMail(t, eng, message, attachment)
	filePath := fmt.Sprintf("/api/messages/%d/attachments/0", serial)
	for _, tc := range []struct{ method, path, body, mime string }{
		{http.MethodPost, "/api/act/post", `{"body":"fixture browser action"}`, "application/json"},
		{http.MethodPost, "/api/upload", "fixture upload", "text/plain"},
		{http.MethodGet, "/api/messages", "", ""},
		{http.MethodGet, filePath, "", ""},
		{http.MethodHead, filePath, "", ""},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			body := &authorityBodyProbe{Reader: strings.NewReader(tc.body)}
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.method == http.MethodPost {
				req.Body = io.NopCloser(body)
				req.Header.Set("Content-Type", tc.mime)
			}
			req.Header.Set("X-Dibs-Local", "fixture-secret")
			req.Header.Set("X-Dibs-Admin", "fixture-password")
			beforeHuman, beforeReads := eng.HumanIdentity(), blobs.reads.Load()
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)

			if res.Code != http.StatusForbidden || res.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("want noncacheable authority refusal, got HTTP %d", res.Code)
			}
			if tc.method != http.MethodHead {
				var refusal struct{ Code, Hint string }
				if err := json.Unmarshal(res.Body.Bytes(), &refusal); err != nil ||
					refusal.Code != "E_HUMAN_AUTHORITY" || refusal.Hint == "" {
					t.Errorf("missing typed authority refusal with a hint, got code %q", refusal.Code)
				}
			}
			if body.reads != 0 || blobs.reads.Load() != beforeReads || eng.HumanIdentity() != beforeHuman {
				t.Error("protected request read the body or stored bytes, or created the human identity")
			}
			if strings.Contains(res.Body.String(), message) || strings.Contains(res.Body.String(), attachment) {
				t.Error("protected request returned fixture private content")
			}
		})
	}
}
