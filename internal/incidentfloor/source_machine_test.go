// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeCutRequiresSourceMachine(t *testing.T) {
	data, err := json.Marshal(Cut{
		Version: 1, Board: "fixture", Snapshot: "none", KeyID: strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeCut(data); err == nil {
		t.Fatal("stop receipt decoder accepted an empty source computer")
	}
}
