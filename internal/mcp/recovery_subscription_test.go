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
		time.Sleep(recoverySubscriptionTTL + time.Second)
		if err := preview(); !recoverySubscriptionHint(err, "subscription") {
			t.Errorf("a quiet authenticated inbox stream must block recovery: %v", err)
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
		time.Sleep(recoverySubscriptionTTL + time.Second)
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
	time.Sleep(recoverySubscriptionTTL)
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
