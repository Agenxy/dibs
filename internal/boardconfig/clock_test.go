// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestClockTrustIsAnExplicitLocalSetting(t *testing.T) {
	dir := t.TempDir()
	writeClockConfig(t, dir, "[clock]\ntrust = \"system\"\n")
	if _, err := Load(dir); err != nil {
		t.Fatalf("the operator cannot trust a locally managed system clock: %v", err)
	}
	writeClockConfig(t, dir, "[clock]\ntrust = \"sometimes\"\n")
	if _, err := Load(dir); err == nil {
		t.Fatal("accepted an unknown clock trust policy")
	}
}

func writeClockConfig(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
