// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestOfflineReaderCutDoesNotClaimACopyOfEmptyHistory(t *testing.T) {
	p := &plan{upgradeCheck: &boardbackup.UpgradeCheck{Cut: boardbackup.Manifest{Version: 1}}}
	if !p.planOfflineReaderCut(errors.New("no local daemon")) || p.startupReaderCut {
		t.Fatal("empty history must follow startup's no-copy policy")
	}
}

func TestFenceCutFailureRestartsOnlyThePreviousDaemon(t *testing.T) {
	dir := t.TempDir()
	previous := filepath.Join(dir, "retained")
	var started []string
	p := &plan{
		dir: dir, installed: filepath.Join(dir, "unavailable-candidate"),
		serving: true,
		upgradeCheck: &boardbackup.UpgradeCheck{
			Build: "candidate", Cut: boardbackup.Manifest{Version: 1, Node: "fixture"},
		},
		readerCut: &upgradeFenceCut{previous: previous, version: "previous"},
		stop:      func(string) error { return nil },
		start: func(binary, dir, unit string, was daemonState) error {
			started = append(started, binary)
			return nil
		},
		confirm: func(string) error { return nil },
	}
	err := p.cutover()
	if err == nil || !strings.Contains(err.Error(), "stopped board or candidate") {
		t.Fatalf("upgrade should fail before starting the candidate: %v", err)
	}
	if len(started) != 1 || started[0] != filepath.Join(previous, "dibd") {
		t.Fatalf("started %v, want only the previous checked build", started)
	}
}

func TestUpgradeTransactionKeepsOneInstallerPerUser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	release, err := lockUpgradeTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if second, err := lockUpgradeTransaction(); err == nil {
		second()
		release()
		t.Fatal("a second upgrade acquired the same install lock")
	}
	release()
	second, err := lockUpgradeTransaction()
	if err != nil {
		t.Fatalf("lock not released after cutover: %v", err)
	}
	second()
}

// The stopped board has no pre-upgrade registry address. Its replacement
// still answers through the configured local profile used by readiness.
func TestPruneReaderCutsConfirmsTheReplacementAfterOfflineStart(t *testing.T) {
	for _, tc := range []struct {
		name, version, diagnostic string
		mcpStatus                 int
	}{
		{name: "matching build", version: "0.0.49"},
		{name: "version request fails", mcpStatus: http.StatusServiceUnavailable, diagnostic: "version query failed"},
		{name: "different build responds", version: "0.0.48", diagnostic: "reported build \"0.0.48\", expected \"0.0.49\""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, oldest := readerCutConfirmationFixture(t, tc.version, tc.mcpStatus)
			if err := p.verify(p.dir); err != nil {
				t.Fatalf("replacement failed the real readiness check: %v", err)
			}
			output := capturedUpgradeOutput(t, p.pruneReaderCuts)
			_, err := os.Stat(oldest)
			if tc.diagnostic == "" {
				if !errors.Is(err, os.ErrNotExist) || strings.Contains(output, "earlier copies were kept") {
					t.Fatalf("verified replacement did not prune the oldest cut: %v\n%s", err, output)
				}
			} else if err != nil || !strings.Contains(output, tc.diagnostic) ||
				!strings.Contains(output, "earlier copies were kept") {
				t.Fatalf("unconfirmed replacement should keep cuts and identify the cause: %v\n%s", err, output)
			}
			if _, err := os.Stat(p.readerCut.published); err != nil {
				t.Fatalf("newest cut was lost: %v", err)
			}
		})
	}
}

func readerCutConfirmationFixture(t *testing.T, version string, status int) (*plan, string) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("upgrade cut pruning requires a private local board")
	}
	home := cliIPCProfile(t)
	dir := filepath.Join(home, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}

	const node = "upgrade-fixture"
	server := newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/board":
			_, _ = fmt.Fprintf(w, `{"node":%q,"agents":[],"serial":7}`, node)
		case "/mcp":
			if status != 0 {
				http.Error(w, "fixture cannot report its version", status)
				return
			}
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"serverInfo":{"version":%q}}}`, version)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", server.URL)
	t.Setenv("DIBS_TRANSPORT", "local")

	store := boardbackup.UpgradeStore(dir)
	if err := boardbackup.PrepareUpgradeStore(store); err != nil {
		t.Fatal(err)
	}
	check := boardbackup.UpgradeCheck{Build: "0.0.49", Cut: boardbackup.Manifest{Version: 1, Node: node}}
	receipt, err := json.Marshal(boardbackup.UpgradeCut{Check: check})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cut-01", "cut-02", "cut-03"} {
		destination := filepath.Join(store, name)
		if err := os.Mkdir(destination, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(destination, "upgrade-cut.json"), receipt, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &plan{
		dir: dir, checked: check.Build, upgradeCheck: &check,
		readerCut: &upgradeFenceCut{store: store, published: filepath.Join(store, "cut-03")},
	}, filepath.Join(store, "cut-01")
}
