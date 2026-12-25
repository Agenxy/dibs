// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestDoctorCommandReportsEveryUnknownUpgradeFile(t *testing.T) {
	home := cliIPCProfile(t)
	dir := filepath.Join(home, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range 20 {
		name := fmt.Sprintf("unknown-upgrade-%02d.json", i)
		names = append(names, name)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(home, "dibs")
	buildCLIFixture(t, bin, ".")
	cmd := procexec.Command(t.Context(), bin, "doctor", "--json", "--ipc-preflight")
	cmd.Env = append(os.Environ(), "HOME="+home, "DIBS_DIR="+dir, "DIBS_ADDR=127.0.0.1:1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Errorf("doctor reports unknown upgrade state healthy: %s", out)
	}
	for _, name := range names {
		if !strings.Contains(string(out), name) {
			t.Errorf("doctor omitted unknown file %s: %s", name, out)
		}
	}
}
