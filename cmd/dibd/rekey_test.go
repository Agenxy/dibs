// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestDaemonColdRekeyEntryPoint(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private directory enforcement is unavailable")
	}
	source, err := filepath.EvalSymlinks(privateDaemonFixtureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	out, err := filepath.EvalSymlinks(privateDaemonFixtureDir(t))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(out, "rekeyed")
	writeLimitBootLedger(t, source, false)
	for name, value := range map[string]string{"lock": "", "dibs.toml": "[limits]\nmax_agents = 12\n"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		incident string
		want     string
	}{
		{"compromised-server", "no automated recovery"},
		{"", "state which machine was compromised"},
		{"compromised-client", ""},
	} {
		t.Run(tc.incident, func(t *testing.T) {
			oldFlags, oldArgs := flag.CommandLine, os.Args
			t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
			t.Setenv("DIBS_DIR", source)
			flag.CommandLine = flag.NewFlagSet("dibd-rekey-test", flag.ContinueOnError)
			os.Args = []string{"dibd", "-dir", source, "-rekey-data", target, "-incident", tc.incident}
			err := run()
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %q, got %v", tc.want, err)
				}
				if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("refused command published output: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(target, boardbackup.RestoreMarker))
			if err != nil {
				t.Fatal(err)
			}
			var receipt boardbackup.RekeyReceipt
			if err := json.Unmarshal(raw, &receipt); err != nil || receipt.Limits.MaxAgents != 12 ||
				receipt.Cut.Node != "limit-boot" || receipt.Cut.Serial != 3 {
				t.Fatalf("rekey didn't use the daemon's source limits or replay: %+v, %v", receipt, err)
			}
			assertRekeyStartupRefused(t, target)
		})
	}
}

func assertRekeyStartupRefused(t *testing.T, target string) {
	t.Helper()
	t.Setenv("DIBS_DIR", target)
	before, err := os.ReadFile(filepath.Join(target, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"-relocate"}} {
		flag.CommandLine = flag.NewFlagSet("dibd-rekey-test", flag.ContinueOnError)
		os.Args = append([]string{"dibd", "-dir", target}, flags...)
		if err := run(); err == nil || !strings.Contains(err.Error(), "re-encrypted board data only") {
			t.Fatalf("daemon did not fence the rekeyed data-only output: %v", err)
		}
	}
	after, err := os.ReadFile(filepath.Join(target, "ledger.jsonl"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("refused startup changed the cold ledger: %v", err)
	}
}
