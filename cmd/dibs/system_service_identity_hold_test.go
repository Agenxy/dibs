// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Enter the real doctor command with a readable private board and a positive
// loaded-job observation. Native process observations are the external double.
// Assert the identity-specific verdict, not an unrelated fixture-owner fault.
func TestSystemServiceMissingIdentityStillChecksLedger(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS loaded system-job diagnosis")
	}
	for _, state := range []string{"missing", "blank", "denied", "valid"} {
		t.Run(state, func(t *testing.T) {
			if state == "denied" && os.Geteuid() == 0 {
				t.Skip("permission-denied fixture requires an unprivileged process")
			}
			p := systemServiceFixture(t)
			if err := os.Mkdir(p.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			seedOfflineUpgradeBoard(t, p.dir)
			if err := os.WriteFile(filepath.Join(p.dir, "local.secret"), []byte(strings.Repeat("a", 64)), 0o600); err != nil {
				t.Fatal(err)
			}
			var endpoints atomic.Int32
			server := newLocalTestServer(t, p.dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/board" {
					endpoints.Add(1)
				}
				_, _ = w.Write([]byte(`{"node":"app-fixture","serial":2}`))
			}))
			defer server.Close()
			t.Setenv("DIBS_ADDR", server.URL)
			node := filepath.Join(p.dir, "node_id")
			switch state {
			case "valid":
				if err := os.WriteFile(node, []byte("app-fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(node); err != nil {
					t.Fatal(err)
				}
			case "blank":
				if err := os.WriteFile(node, []byte(" \n\t"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "denied":
				if err := os.Chmod(node, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(node, 0o600); err != nil {
						t.Error(err)
					}
				})
				if _, err := os.ReadFile(node); !os.IsPermission(err) {
					t.Fatal("setup: node permission was not actually denied", err)
				}
			}
			reader, process, executable := readSystemServiceJob, systemProcessIdentity, systemProcessExecutable
			t.Cleanup(func() {
				readSystemServiceJob, systemProcessIdentity, systemProcessExecutable = reader, process, executable
			})
			readSystemServiceJob = func(label string, _ time.Duration) ([]byte, error) {
				if label == p.label() {
					return systemLoadedFixture(p), nil
				}
				return nil, errAppServiceNotLoaded
			}
			systemProcessExecutable = func(int) (string, error) { return p.program, nil }
			systemProcessIdentity = func(int) (systemServiceIdentity, error) {
				return systemServiceIdentity{uid: strconv.Itoa(os.Getuid()), gid: strconv.Itoa(os.Getgid())}, nil
			}
			out, doctorErr := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			var report doctorReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err, out)
			}
			ledger, loaded, identityProblem, unknown := false, false, false, false
			for _, check := range report.Checks {
				ledger = ledger || strings.HasPrefix(check.What, "system board ledger chain intact")
				loaded = loaded || check.What == "loaded system arguments match file"
				identityProblem = identityProblem || (check.Level == "problem" &&
					(check.What == "system board node_id is missing" || check.What == "system board node_id is blank"))
				unknown = unknown || (check.Level == "warning" && check.What == "system board identity not checked")
			}
			if !loaded || !ledger {
				t.Fatal("loaded-job setup or readable ledger check was suppressed", loaded, ledger, out)
			}
			// doctor first takes one board snapshot for client-version drift.
			// A valid identity adds exactly one authenticated comparison; the
			// missing/blank/denied cases must not add that second request.
			if state == "valid" {
				if endpoints.Load() != 2 || identityProblem || unknown ||
					!strings.Contains(out, "authenticated system board answers with the expected node") {
					t.Fatal("valid identity control did not compare the authenticated endpoint", endpoints.Load(), out)
				}
				return
			}
			if endpoints.Load() != 1 {
				t.Fatal("endpoint was compared without a verified local identity", endpoints.Load(), out)
			}
			if state == "denied" {
				if identityProblem || !unknown {
					t.Fatal("read denial was not preserved as UNKNOWN", out)
				}
			} else if !identityProblem || doctorErr == nil {
				t.Fatal("missing/blank local identity was not a specific nonzero problem", doctorErr, out)
			}
		})
	}
}
