// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

func TestBootstrapOpeningMetadataAndDoctorEvidence(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "dibs")
	if out, err := procexec.Command(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build real bridge: %v %s", err, out)
	}
	for _, method := range []string{"server/discover", "initialize"} {
		for _, what := range []string{"opening-metadata", "served-catalog"} {
			t.Run(method+"/"+what, func(t *testing.T) {
				dir := cliIPCProfile(t)
				writeJoinFixture(t, filepath.Join(dir, "local.secret"), strings.Repeat("a", 64))
				writeJoinFixture(t, filepath.Join(dir, "dibs.toml"), "[wake]\nsockets = false\n")
				t.Setenv("HOME", dir)
				t.Setenv("DIBS_DIR", dir)
				machine := hostID()
				if machine == "" {
					t.Fatal("fixture host identity is unavailable")
				}
				writeJoinFixture(t, filepath.Join(dir, "node_id"), machine)
				eng := startupEngine(t, dir, machine)
				b := newColdBridge(t, bin, dir, "http://"+testport.Outage(t))
				params := map[string]any{"protocolVersion": "2025-11-25"}
				meta := map[string]any{}
				if method == "server/discover" {
					meta["io.modelcontextprotocol/protocolVersion"] = "2026-07-28"
					params = map[string]any{"_meta": meta}
				}
				b.send(t, 1, method, params)
				if reply := b.reply(t, 1, 8*time.Second); reply["result"] == nil {
					t.Fatalf("offline opening failed: %v", reply)
				}
				b.send(t, 2, "tools/list", map[string]any{"_meta": meta})
				if reply := b.reply(t, 2, 8*time.Second); reply["result"] == nil {
					t.Fatalf("offline tool catalog failed: %v", reply)
				}
				if what == "opening-metadata" {
					methods := []string{"prompts/list", "resources/list", "resources/templates/list"}
					if method == "initialize" {
						methods = append(methods, "ping")
					}
					for i, opening := range methods {
						b.send(t, 20+i, opening, map[string]any{"_meta": meta})
						reply := b.reply(t, 20+i, 3*time.Second)
						result, _ := reply["result"].(map[string]any)
						if result == nil {
							t.Fatalf("advertised offline opening %s failed: %v", opening, reply)
						}
						if opening == "prompts/list" {
							encoded, _ := json.Marshal(result)
							if !strings.Contains(string(encoded), `"name":"board"`) {
								t.Fatal("compiled board prompt disappeared")
							}
						}
					}
					b.send(t, 30, "resources/read", map[string]any{"uri": "dibs://board", "_meta": meta})
					if reply := b.reply(t, 30, 3*time.Second); reply["error"] == nil {
						t.Fatalf("offline resource data was fabricated: %v", reply)
					}
					return
				}
				newLocalTestServer(t, dir, mcp.New(eng))
				// No further request on the harness pipe: recovery itself must
				// report the bytes already written, not rely on a model call.
				row := recoveredCatalogRow(t, eng, b.pid)
				if row.Hash == "" || row.Hash != row.CurrentHash || row.Revision == 0 {
					t.Fatalf("recovered bridge would get an unknown/different catalog warning: %+v", row)
				}
				observed, err := harnessenv.AppForBridges(t.Context(), []harnessenv.BridgeIncarnation{{PID: row.PID, Start: row.StartedAt}})
				if err != nil || len(observed) != 1 || !observed[0].Present {
					t.Fatalf("doctor setup did not independently find this live process: %v %v", observed, err)
				}
				var warnings []string
				checkBridgeToolCatalogs(&boardView{HostID: machine, BridgeToolCatalogs: []engine.BridgeToolCatalog{row}},
					func(what, fix string) { warnings = append(warnings, what+" "+fix) })
				for _, warning := range warnings {
					if strings.Contains(warning, "catalog") {
						t.Fatalf("doctor warned after identical-catalog recovery: %s", warning)
					}
				}
			})
		}
	}
}

func recoveredCatalogRow(t *testing.T, eng *engine.Engine, pid int) engine.BridgeToolCatalog {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	for {
		board, err := eng.Board(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if rows, ok := board["bridge_tool_catalogs"].([]engine.BridgeToolCatalog); ok {
			for _, row := range rows {
				if row.PID == pid {
					return row
				}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("recovery produced no admitted served-catalog evidence")
		case <-time.After(20 * time.Millisecond):
		}
	}
}
