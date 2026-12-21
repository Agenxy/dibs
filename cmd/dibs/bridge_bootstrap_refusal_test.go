// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

func TestBridgeBootstrapPreservesSpecificRefusals(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dibs")
	if out, err := procexec.Command(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build production bridge: %v %s", err, out)
	}
	for _, method := range []string{"server/discover", "initialize"} {
		for _, refusal := range []string{"credential", "protocol", "unsafe-socket", "untrusted-tls", "headers-then-stall", "truncated-rpc"} {
			t.Run(method+"/"+refusal, func(t *testing.T) {
				dir := cliIPCProfile(t)
				writeJoinFixture(t, filepath.Join(dir, "local.secret"), strings.Repeat("a", 64))
				address := "http://" + testport.Outage(t)
				switch refusal {
				case "unsafe-socket":
					if err := os.Symlink(filepath.Join(dir, "local.secret"), localtransport.Path(dir)); err != nil {
						t.Fatal(err)
					}
				case "untrusted-tls":
					srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						t.Error("untrusted connection reached HTTP")
						w.WriteHeader(http.StatusNoContent)
					}))
					t.Cleanup(srv.Close)
					address = srv.URL
				default:
					newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						var req map[string]any
						if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
							t.Error("refusal fixture decode:", err)
							return
						}
						if refusal == "credential" {
							http.Error(w, "fixture credential denied", http.StatusUnauthorized)
							return
						}
						if refusal == "headers-then-stall" {
							w.WriteHeader(http.StatusUnauthorized)
							w.(http.Flusher).Flush()
							<-r.Context().Done()
							return
						}
						if refusal == "truncated-rpc" {
							_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":`))
							return
						}
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"jsonrpc": "2.0", "id": req["id"],
							"error": map[string]any{"code": -32022, "message": "fixture unsupported protocol", "data": map[string]any{"hint": "select the advertised protocol"}},
						})
					}))
				}
				b := newColdBridge(t, bin, dir, address)
				b.send(t, 1, method, map[string]any{})
				reply := b.reply(t, 1, 8*time.Second)
				if reply["result"] != nil || reply["error"] == nil {
					t.Fatalf("%s became healthy-looking bootstrap success: %v", refusal, reply)
				}
				encoded, err := json.Marshal(reply)
				if err != nil {
					t.Fatal(err)
				}
				needle := map[string]string{
					"credential": "fixture credential denied", "protocol": "fixture unsupported protocol",
					"unsafe-socket": "unsafe", "untrusted-tls": "certificate",
					"headers-then-stall": "HTTP 401", "truncated-rpc": "cut short",
				}[refusal]
				if !strings.Contains(string(encoded), needle) {
					t.Fatalf("specific %s refusal lost %q: %s", refusal, needle, encoded)
				}
			})
		}
	}
}

func TestBridgeBoardAppearsDuringOpening(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dibs")
	if out, err := procexec.Command(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build production bridge: %v %s", err, out)
	}
	for _, method := range []string{"server/discover", "initialize"} {
		t.Run(method, func(t *testing.T) {
			dir := cliIPCProfile(t)
			writeJoinFixture(t, filepath.Join(dir, "local.secret"), strings.Repeat("a", 64))
			handler := coldCatalogHandler(mcp.New(startupEngine(t, dir)))
			newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The real request has reached the board, rather than merely
				// sleeping while the CLI has not yet started reading stdin.
				time.Sleep(100 * time.Millisecond)
				handler.ServeHTTP(w, r)
			}))
			b := newColdBridge(t, bin, dir, "http://"+testport.Outage(t))
			b.send(t, 1, method, map[string]any{})
			reply := b.reply(t, 1, 8*time.Second)
			result, _ := reply["result"].(map[string]any)
			meta, _ := result["_meta"].(map[string]any)
			if result["instructions"] != "authoritative fixture board instructions" || meta["com.dibs/bootstrap"] == true {
				t.Fatalf("a board that answered during opening lost authority: %v", reply)
			}
			b.send(t, 2, "tools/list", map[string]any{})
			encoded, _ := json.Marshal(b.reply(t, 2, 8*time.Second))
			if !strings.Contains(string(encoded), "board_only_fixture_tool") {
				t.Fatalf("board catalog replaced by compiled catalog: %s", encoded)
			}
		})
	}
}
