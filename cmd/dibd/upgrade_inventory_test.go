// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestUpgradeCheckReportsEveryUnknownFileBeforeWriting(t *testing.T) {
	for _, machine := range []string{"0", "1"} {
		t.Run(machine, func(t *testing.T) {
			dir, ledgerPath, _ := unfencedUpgradeBoard(t, 1)
			addr, stop := qStartBoard(t, dir)
			defer stop()
			before, err := os.ReadFile(ledgerPath)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			if err := os.Mkdir(filepath.Join(dir, "payload"), 0o700); err != nil {
				t.Fatal(err)
			}
			names = append(names, "payload")
			for i := range 20 {
				name := fmt.Sprintf("unknown-upgrade-%02d.json", i)
				names = append(names, name)
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestQDaemonChild$")
			cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_Q_DAEMON_CHILD=1", "DIBS_Q_CHECK=1",
				"DIBS_DIR="+dir, "DIBS_ADDR=127.0.0.1:1", boardbackup.UpgradeCheckEnv+"="+machine)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Errorf("candidate check licensed an upgrade with unknown state: %s", out)
			}
			for _, name := range names {
				if !strings.Contains(string(out), name) {
					t.Errorf("candidate check omitted %s: %s", name, out)
				}
			}
			after, err := os.ReadFile(ledgerPath)
			if err != nil || !bytes.Equal(after, before) {
				t.Fatalf("read-only check changed the ledger: %v", err)
			}
			client := &http.Client{Timeout: time.Second}
			resp, err := client.Get("http://" + addr + "/livez")
			if err != nil {
				t.Fatal("candidate refusal stopped the existing daemon:", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatal("existing daemon no longer serves:", resp.StatusCode)
			}
		})
	}
}
