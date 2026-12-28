// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agenxy/dibs/internal/selfupdate"
)

func TestDoctorDistinguishesRestrictedCredentialInventory(t *testing.T) {
	const summary = "3 agents with explicit or unconfirmed credentials · fixture-a (+2 more)"
	const unavailable = "agent credential inventory unavailable because human protection is on"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"off", http.StatusOK, `{"explicit_count":3,"explicit_names":["fixture-a"],"explicit_remaining":2}`, summary},
		{"protected", http.StatusForbidden, `{"code":"E_HUMAN_AUTHORITY","hint":"use a trusted seat"}`, unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := cliIPCProfile(t)
			t.Setenv("HOME", dir)
			t.Setenv("DIBS_DIR", dir)
			t.Setenv("DIBS_NOTIFY", "off")
			t.Setenv(selfupdate.SkipEnv, "1")
			if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte("fixture-secret\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int32
			daemon := newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && r.URL.Path == "/api/agent-credentials" {
					reads.Add(1)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
			}))
			defer daemon.Close()
			t.Setenv("DIBS_ADDR", strings.TrimPrefix(daemon.URL, "http://"))

			out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			var report struct {
				doctorReport
				Incomplete bool `json:"incomplete"`
			}
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal("doctor did not return its report:", err)
			}
			prose, _ := captureStdout(t, func() error { return doctor(nil) })
			if reads.Load() < 2 {
				t.Fatal("fixture inventory was not reached through both doctor modes")
			}
			found := false
			for _, check := range report.Checks {
				if check.What == tc.want {
					found = check.Level == "note" && check.Fix == ""
				}
			}
			if !found || !strings.Contains(prose, tc.want) {
				t.Errorf("doctor omitted the expected informational result %q", tc.want)
			}
			restricted := tc.status == http.StatusForbidden
			if report.Incomplete != restricted || strings.Contains(prose, "checks incomplete") != restricted ||
				restricted && (report.Healthy || strings.Contains(prose, "no problems found")) {
				t.Error("doctor misreported credential-inventory coverage")
			}
		})
	}
}
