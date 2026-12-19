// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/serviceauth"
)

func serviceReceiptFixture(t *testing.T, version string, human bool) (*httptest.Server, *sendReceiptLedger, string, string) {
	t.Helper()
	ordinary, gate, _ := sendReceiptServer(t, t.TempDir())
	admin := sendReceiptSetup(t, ordinary, version)
	eng := gate.mcp.eng
	if _, err := eng.GrantRole(t.Context(), "sender", core.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	to := "worker"
	if human {
		var err error
		to, _, err = eng.HumanAgent(t.Context())
		if err != nil {
			t.Fatal(err)
		}
	}
	minted := serviceSenderCall(t, ordinary, version, map[string]any{"token": admin, "action": "add", "name": "receipt service", "recipients": []string{to}})
	credential, ok := minted["credential"].(string)
	if !ok || credential == "" {
		t.Fatal("setup: credential not issued")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, err := eng.AuthenticateService(r.Context(), r.Header.Get(serviceauth.Header))
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(err)
			return
		}
		gate.mcp.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(gate.unblock)
	return srv, gate, credential, to
}

func serviceReceiptHTTP(ctx context.Context, srv *httptest.Server, version, key string, args any) sendReceiptReply {
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "send", "arguments": args},
	})
	if err != nil {
		return sendReceiptReply{err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(body))
	if err != nil {
		return sendReceiptReply{err: err}
	}
	req.Header.Set(serviceauth.Header, key)
	req.Header.Set("MCP-Protocol-Version", version)
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		return sendReceiptReply{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct{ Type, Text string }
		}
		Error json.RawMessage
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return sendReceiptReply{err: err}
	}
	if resp.StatusCode != http.StatusOK || len(out.Error) != 0 || len(out.Result.Content) != 1 {
		return sendReceiptReply{err: fmt.Errorf("unexpected service HTTP result: %d", resp.StatusCode)}
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(out.Result.Content[0].Text), &payload); err != nil {
		return sendReceiptReply{err: err}
	}
	return sendReceiptReply{payload: payload, isError: out.Result.IsError}
}

func TestServiceUnknownReceiptUsesAvailableActionsAndExactIDThroughHTTP(t *testing.T) {
	for _, tc := range []struct {
		version              string
		quotedID, identified bool
	}{
		{"2026-07-28", false, true}, {"2025-11-25", true, true}, {"2026-07-28", false, false},
	} {
		t.Run(fmt.Sprintf("%s-quotedID%t-id%t", tc.version, tc.quotedID, tc.identified), func(t *testing.T) {
			srv, gate, key, to := serviceReceiptFixture(t, tc.version, false)
			args := map[string]any{"to": to, "type": "notify", "body": "service timeout evidence"}
			if tc.identified {
				args["op_id"] = "service-timeout-event"
				if tc.quotedID {
					args["op_id"] = `"service-timeout-event"`
				}
			}
			var wire any = args
			gate.armed.Store(true)
			ctx, cancel := context.WithTimeout(t.Context(), 6500*time.Millisecond)
			defer cancel()
			answer := make(chan sendReceiptReply, 1)
			go func() { answer <- serviceReceiptHTTP(ctx, srv, tc.version, key, wire) }()
			var serial uint64
			select {
			case serial = <-gate.entered:
			case reply := <-answer:
				t.Fatalf("setup: service never reached real appended ledger gate: %+v", reply)
			case <-time.After(3 * time.Second):
				t.Fatal("setup: service did not enter ledger gate")
			}
			reply := <-answer
			if reply.err != nil || !reply.isError || reply.payload["code"] != "E_SEND_OUTCOME_UNKNOWN" {
				t.Fatalf("service budget did not return structured unknown: %+v", reply)
			}
			hint, _ := reply.payload["hint"].(string)
			if tc.identified {
				if reply.payload["op_id"] != args["op_id"] || !strings.Contains(hint, "same op_id") || !strings.Contains(hint, "same payload") {
					t.Error("service receipt lost its accepted argument-form retry evidence")
				}
			} else if !strings.Contains(strings.ToLower(hint), "ask a board admin") || strings.Contains(hint, "Check the board") {
				t.Error("service without retry ID was told to perform a read it cannot make")
			}
			gate.unblock()
			if tc.identified {
				assertSendReceiptRetry(t, serviceReceiptHTTP(t.Context(), srv, tc.version, key, wire), serial)
			}
		})
	}
}

func TestServiceQuotedWholeArgumentsRemainRefusedThroughHTTP(t *testing.T) {
	srv, gate, key, to := serviceReceiptFixture(t, "2025-11-25", false)
	args := map[string]any{"to": to, "type": "notify", "body": "object-only service control"}
	positive := serviceReceiptHTTP(t.Context(), srv, "2025-11-25", key, args)
	if positive.err != nil || positive.isError || positive.payload["ok"] != true {
		t.Fatal("setup: valid object control failed")
	}
	before := gate.appends.Load()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	negative := serviceReceiptHTTP(t.Context(), srv, "2025-11-25", key, string(raw))
	if negative.err != nil || !negative.isError || negative.payload["code"] != "E_SERVICE_SCOPE" || gate.appends.Load() != before {
		t.Fatal("quoted whole arguments were accepted or reached the ledger")
	}
}

func TestServiceDurableReceiptDoesNotAdviseUnavailableReadsThroughHTTP(t *testing.T) {
	srv, gate, key, to := serviceReceiptFixture(t, "2026-07-28", true)
	notifier := &slowSendAdvisory{entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(notifier.release) }) }
	t.Cleanup(release)
	gate.mcp.eng.SetHumanNotifier(notifier)
	ctx, cancel := context.WithTimeout(t.Context(), 6500*time.Millisecond)
	defer cancel()
	answer := make(chan sendReceiptReply, 1)
	args := map[string]any{"to": to, "type": "notify", "body": "durable service evidence", "op_id": "service-known-event"}
	go func() { answer <- serviceReceiptHTTP(ctx, srv, "2026-07-28", key, args) }()
	select {
	case <-notifier.entered:
	case reply := <-answer:
		t.Fatalf("setup: real post-receipt human advisory was not reached: %+v", reply)
	case <-time.After(3 * time.Second):
		t.Fatal("setup: service never entered human advisory")
	}
	reply := <-answer
	if reply.err != nil || reply.isError || reply.payload["ok"] != true || reply.payload["msg_serial"] == nil {
		t.Fatalf("known durable receipt was lost: %+v", reply)
	}
	advice, _ := reply.payload["advisories"].(string)
	if strings.Contains(advice, "read_mail") || !strings.Contains(strings.ToLower(advice), "admin") {
		t.Error("service durable receipt advised an unavailable read")
	}
	release()
}
