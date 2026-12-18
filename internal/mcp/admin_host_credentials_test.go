// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestAdminHostCredentialsMCP(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "ledger.jsonl")
			journal, err := ledger.Open(path, "test", box)
			if err != nil {
				t.Fatal(err)
			}
			eng := engine.New(core.NewState("test", core.DefaultLimits()), journal, nil)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { eng.Run(ctx); close(done) }()
			srv := httptest.NewServer(New(eng))
			t.Cleanup(func() { srv.Close(); cancel(); <-done; _ = journal.Close() })
			events, unsubscribe := eng.Subscribe(0)
			defer unsubscribe()
			token := registerOn(t, srv, version, "host-admin")
			call := func(action string) map[string]any {
				t.Helper()
				data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "host_credentials", "arguments": map[string]any{"token": token, "action": action, "host_id": "joining-host", "label": "Desk"}}})
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(data))
				req.Header.Set("MCP-Protocol-Version", version)
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.Header.Get("Cache-Control") != "no-store" {
					t.Fatal("credential RPC missing no-store")
				}
				var out struct {
					Result struct{ Content []struct{ Text string } }
				}
				if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
					t.Fatal(err)
				}
				if len(out.Result.Content) != 1 {
					t.Fatal("credential RPC missing result")
				}
				var payload map[string]any
				if err := json.Unmarshal([]byte(out.Result.Content[0].Text), &payload); err != nil {
					t.Fatal(err)
				}
				return payload
			}
			for _, role := range []string{core.RoleMember, core.RoleCoordinator} {
				if _, err := eng.GrantRole(context.Background(), "host-admin", role); err != nil {
					t.Fatal(err)
				}
				for _, action := range []string{"add", "list", "revoke"} {
					got := call(action)
					if got["code"] != "E_NOT_ADMIN" || !strings.Contains(got["hint"].(string), "dibs admin admin") {
						t.Fatalf("role %s action %s not refused: %v", role, action, got)
					}
				}
			}
			if _, err := eng.GrantRole(context.Background(), "host-admin", core.RoleAdmin); err != nil {
				t.Fatal(err)
			}
			added := call("add")
			secret, _ := added["credential"].(string)
			if secret == "" {
				t.Fatalf("missing one-time credential: %v", added)
			}
			listed := call("list")
			active, release, err := eng.AuthenticateHost(ctx, secret)
			if err != nil {
				t.Fatal("issued credential does not authenticate")
			}
			defer release()
			if got := call("add"); got["credential"] != nil || got["code"] != "E_HOST_CREDENTIAL" {
				t.Fatal("duplicate add did not refuse")
			}
			encoded, err := json.Marshal(listed)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), secret) || listed["hosts"] == nil {
				t.Fatal("list missing or disclosed credential")
			}
			if got := call("revoke"); got["revoked"] != true {
				t.Fatalf("revoke: %v", got)
			}
			wait, stop := context.WithTimeout(ctx, 2*time.Second)
			defer stop()
			select {
			case <-active.Done():
			case <-wait.Done():
				t.Fatal("revocation did not cancel active issuance")
			}
			if _, _, err := eng.AuthenticateHost(ctx, secret); err == nil {
				t.Fatal("revoked secret still authenticates")
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("raw credential entered ledger")
			}
			count := 0
			for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
				var record ledger.Line
				if err := json.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				if err := box.DecryptOp(record.Op); err != nil {
					t.Fatal(err)
				}
				decoded, err := json.Marshal(record.Op)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(decoded, []byte(secret)) {
					t.Fatal("credential in decrypted op")
				}
				if record.Op.Kind == core.OpHostCredentialAdd || record.Op.Kind == core.OpHostCredentialRevoke {
					count++
					if record.Op.AgentID != "host-admin" {
						t.Fatal("credential op missing admin actor")
					}
				}
			}
			if count != 2 {
				t.Fatalf("credential op count %d", count)
			}
			eventCount := 0
			for {
				select {
				case event := <-events:
					if event.Type == "host.credential_added" || event.Type == "host.credential_revoked" {
						eventCount++
					}
					data, err := json.Marshal(event)
					if err != nil {
						t.Fatal(err)
					}
					if bytes.Contains(data, []byte(secret)) {
						t.Fatal("credential in event")
					}
				default:
					if eventCount != 2 {
						t.Fatalf("credential events not observed: %d", eventCount)
					}
					return
				}
			}
		})
	}
}
