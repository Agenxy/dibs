// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
)

const recoverySubscriptionTTL = 20 * time.Second

type recoveryStreamLedger struct{}

func (recoveryStreamLedger) Append(uint64, time.Time, *core.Op) error { return nil }

type recoveryStreamProber struct{}

func (recoveryStreamProber) Alive(int) bool                { return true }
func (recoveryStreamProber) StartMillis(int) (int64, bool) { return 5000, true }

type recoveryStreamRecorder struct {
	*httptest.ResponseRecorder
	flushed chan struct{}
	first   sync.Once
}

func (r *recoveryStreamRecorder) Flush() {
	r.ResponseRecorder.Flush()
	r.first.Do(func() { close(r.flushed) })
}

func TestQuietInboxSubscriptionBlocksSharedProcessRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, source, preview := recoveryStreamFixture(t)
		srv := New(e)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := recoverySubscriptionRequest(t, ctx, "2026-07-28", "", "subscriptions/listen", map[string]any{
			"notifications": map[string]any{"resourceSubscriptions": []string{"dibs://inbox"}},
			"_meta":         map[string]any{metaTokenKey: source},
		})
		rec := &recoveryStreamRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{})}
		finished := make(chan struct{})
		go func() {
			srv.ServeHTTP(rec, req)
			close(finished)
		}()
		select {
		case <-rec.flushed:
		case <-finished:
			t.Fatalf("setup listener ended instead of opening: %s", rec.Body.String())
		}
		<-time.After(recoverySubscriptionTTL + time.Second)
		if err := preview(); !recoverySubscriptionHint(err, "close the client") ||
			!strings.Contains(err.Error(), "an unknown connection") {
			t.Errorf("an older quiet authenticated inbox stream must block recovery with an actionable hint: %v", err)
		}
		cancel()
		<-finished
		if !strings.Contains(rec.Body.String(), "notifications/subscriptions/acknowledged") {
			t.Fatal("setup did not open an authenticated subscription")
		}
		requireWindowFromSubscriptionClose(t, preview)
	})
}

func TestLegacyInboxSubscriptionBlocksSharedProcessRecoveryUntilUnsubscribe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, source, preview := recoveryStreamFixture(t)
		srv := New(e)
		session := srv.sessions.create(false, nil)
		call := func(method string) {
			req := recoverySubscriptionRequest(t, t.Context(), "2025-11-25", session, method, map[string]any{
				"uri": "dibs://inbox", "_meta": map[string]any{metaTokenKey: source},
			})
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			var env map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env["error"] != nil || env["result"] == nil {
				t.Fatalf("setup %s failed: %s", method, rec.Body.String())
			}
		}
		call("resources/subscribe")
		<-time.After(recoverySubscriptionTTL + time.Second)
		if err := preview(); !recoverySubscriptionHint(err, "subscription") {
			t.Errorf("legacy authenticated inbox subscription must block recovery: %v", err)
		}
		call("resources/unsubscribe")
		requireWindowFromSubscriptionClose(t, preview)
	})
}

func requireWindowFromSubscriptionClose(t *testing.T, preview func() error) {
	t.Helper()
	if err := preview(); !recoverySubscriptionHint(err, "remaining") {
		t.Errorf("a full quiet window must start after subscription close: %v", err)
	}
	<-time.After(recoverySubscriptionTTL)
	if err := preview(); err != nil {
		t.Fatalf("recovery should be eligible after the closed subscription's full quiet window: %v", err)
	}
}

func recoverySubscriptionHint(err error, word string) bool {
	var fault *core.Error
	return errors.As(err, &fault) && strings.Contains(fault.Hint, word)
}

func recoverySubscriptionRequest(t *testing.T, ctx context.Context, version, session, method string, params any) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", version)
	req.Header.Set("Mcp-Session-Id", session)
	return req
}

func recoveryStreamFixture(t *testing.T) (*engine.Engine, string, func() error) {
	t.Helper()
	limits := core.DefaultLimits()
	limits.IdleTTL = recoverySubscriptionTTL
	e := engine.New(core.NewState("recovery-stream", limits), recoveryStreamLedger{}, recoveryStreamProber{})
	e.SetHumanNotifier(desktopFixture{available: false})
	ctx, closeEngine := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { e.Run(ctx); close(stopped) }()
	t.Cleanup(func() { closeEngine(); <-stopped })
	register := func(name string, pid int) string {
		t.Helper()
		res, err := e.Do(ctx, &core.Op{
			Kind: core.OpRegister, Name: name, Nonce: name + "-credential", SessionID: name + "-session",
			AgentKind: core.KindPersistent, PID: pid,
			Agent: &core.AgentInfo{HostID: e.HostID(), Harness: "Claude Code", Surface: "claude-desktop"},
		})
		if err != nil {
			t.Fatalf("setup register %s: %v", name, err)
		}
		token := res["token"].(string)
		if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: token}); err != nil {
			t.Fatalf("setup check_in %s: %v", name, err)
		}
		return token
	}
	lead := register("lead", 500)
	if _, err := e.GrantRole(ctx, "lead", core.RoleCoordinator); err != nil {
		t.Fatal("setup coordinator:", err)
	}
	source := register("source", 501)
	register("survivor", 501)
	return e, source, func() error {
		_, err := e.MergeAgents(ctx, lead, "source", "survivor", engine.MergeOptions{DryRun: true})
		return err
	}
}

func TestLegacyInboxSubscriptionRestoresOldSessionAndDelivers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, source, preview := recoveryStreamFixture(t)
		// Recreate the transport with empty session stores, as it starts
		// after a daemon restart with the agent's board credential intact.
		old := New(e)
		session := old.sessions.create(true, &clientInfoJSON{Name: "legacy-client"})
		srv := New(e)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp", nil)
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Mcp-Session-Id", session)
		rec := httptest.NewRecorder()
		finished := make(chan struct{})
		go func() {
			srv.ServeHTTP(rec, req)
			close(finished)
		}()
		synctest.Wait()
		subscribeLegacyRecoveryInbox(t, srv, session, source)
		if srv.sessions.wantsUI(req) || srv.sessions.clientFor(req) != nil {
			t.Fatal("restored session inherited capabilities or client info from before restart")
		}
		if _, err := e.Do(t.Context(), &core.Op{
			Kind: core.OpSendMessage, Token: source, To: "source", MsgType: core.MsgNotify, Body: "mail after transport restart",
		}); err != nil {
			t.Fatal("setup send:", err)
		}
		synctest.Wait()
		cancel()
		<-finished
		if !strings.Contains(rec.Body.String(), "notifications/resources/updated") ||
			!strings.Contains(rec.Body.String(), "dibs://inbox") {
			t.Fatalf("old session's GET stream did not receive the inbox update: %s", rec.Body.String())
		}
		<-time.After(recoverySubscriptionTTL)
		if err := preview(); !recoverySubscriptionHint(err, "subscription") {
			t.Fatalf("restored legacy subscription must retain its recovery hold: %v", err)
		}
	})
}

func TestEvictingARestoredLegacyInboxSessionReleasesItsRecoveryHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, source, preview := recoveryStreamFixture(t)
		session := New(e).sessions.create(false, nil)
		srv := New(e)
		subscribeLegacyRecoveryInbox(t, srv, session, source)
		<-time.After(recoverySubscriptionTTL)
		if err := preview(); !recoverySubscriptionHint(err, "subscription") {
			t.Fatalf("restored subscription never acquired its recovery hold: %v", err)
		}
		for range maxSessions {
			srv.sessions.create(false, nil)
		}
		if srv.legacy.get(session).inbox {
			t.Fatal("restored inbox subscription outlived its evicted session")
		}
		requireWindowFromSubscriptionClose(t, preview)
	})
}

func subscribeLegacyRecoveryInbox(t *testing.T, srv *Server, session, source string) {
	t.Helper()
	req := recoverySubscriptionRequest(t, t.Context(), "2025-11-25", session, "resources/subscribe", map[string]any{
		"uri": "dibs://inbox", "_meta": map[string]any{metaTokenKey: source},
	})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("legacy inbox subscription returned invalid JSON: %s", rec.Body.String())
	}
	if env["error"] != nil || env["result"] == nil {
		t.Fatalf("legacy inbox subscription must accept an old session ID: %s", rec.Body.String())
	}
}

func TestLegacyInboxRestorationSurvivesDelayedEviction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, source, preview := recoveryStreamFixture(t)
		srv := New(e)
		session := srv.sessions.create(true, &clientInfoJSON{Name: "legacy-client"})
		subscribeLegacyRecoveryInbox(t, srv, session, source)
		req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		req.Header.Set("Mcp-Session-Id", session)
		if client := srv.sessions.clientFor(req); client == nil || client.Name != "legacy-client" || !srv.sessions.wantsUI(req) {
			t.Fatal("subscribing replaced a known session's handshake metadata")
		}
		for i := 1; i < maxSessions; i++ {
			srv.sessions.create(false, nil)
		}

		evicted := make(chan struct{})
		continueEviction := make(chan struct{})
		var once sync.Once
		resumeEviction := func() { once.Do(func() { close(continueEviction) }) }
		defer resumeEviction()
		forget := srv.sessions.onEvict
		srv.sessions.onEvict = func(id string) {
			if id == session {
				close(evicted)
				<-continueEviction
			}
			forget(id)
		}
		finished := make(chan struct{})
		go func() {
			srv.sessions.create(false, nil)
			close(finished)
		}()
		select {
		case <-evicted:
		case <-finished:
			t.Fatal("subscribing to an existing session changed its FIFO position")
		}
		subscribeLegacyRecoveryInbox(t, srv, session, source)
		resumeEviction()
		<-finished

		if !srv.legacy.get(session).inbox {
			t.Fatal("delayed eviction removed the restored inbox subscription")
		}
		<-time.After(recoverySubscriptionTTL)
		if err := preview(); !recoverySubscriptionHint(err, "subscription") {
			t.Fatalf("delayed eviction released the restored subscription's hold: %v", err)
		}
	})
}
