// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/bridgeoutage"
	"github.com/agenxy/dibs/internal/paths"
)

func TestDoctorJoinedOutageReceiptWarningPrecedesUnavailableCredential(t *testing.T) {
	dir := usedDoctorProfile(t)
	for name, body := range map[string]string{
		paths.JoinedHostMode: "joined\n", bridgeoutage.StateFile: "{damaged-derived-receipt",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := &diagnosis{json: true}
	if err := d.checkJoinedHostCredential(dir); err == nil {
		t.Fatal("fixture must refuse its absent host credential before any network request")
	}
	found := false
	for _, c := range d.checks {
		found = found || c.Level == "warning" && strings.Contains(c.What, "outage alert history is UNKNOWN") && strings.Contains(c.Fix, "may repeat")
	}
	if !found {
		t.Fatalf("doctor hid the disabled outage notice: %+v", d.checks)
	}
	body, err := os.ReadFile(filepath.Join(dir, bridgeoutage.StateFile))
	if err != nil || string(body) != "{damaged-derived-receipt" {
		t.Fatal("diagnosis repaired or removed derived receipt", err)
	}
}
