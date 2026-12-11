// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHostCredentialOpsFoldTheirLifecycle(t *testing.T) {
	const host = "remote-fixture"
	state := NewState("hub-fixture", DefaultLimits())
	for i, record := range []string{
		`{"kind":"host_credential_add","host_credential":{"host_id":"remote-fixture","label":"Desk","verifier":"` + strings.Repeat("a", 64) + `"}}`,
		`{"kind":"host_credential_revoke","host_credential":{"host_id":"remote-fixture"}}`,
	} {
		var op Op
		if err := json.Unmarshal([]byte(record), &op); err != nil {
			t.Fatal(err)
		}
		result, events, err := state.Apply(&op, time.Unix(int64(i+1), 0))
		if err != nil || result["host_id"] != host || len(events) != 1 || state.Serial != uint64(i+1) {
			t.Fatalf("fold %s: result=%v events=%v serial=%d err=%v", op.Kind, result, events, state.Serial, err)
		}
		encoded, err := json.Marshal(events)
		if err != nil || strings.Contains(string(encoded), strings.Repeat("a", 64)) {
			t.Fatalf("event exposed credential verifier: %s (%v)", encoded, err)
		}
	}
}
