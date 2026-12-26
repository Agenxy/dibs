// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/incidentfloor"
)

// Both HTTP and native IPC are the built daemon's production routes. Only
// launchd and account observations are doubled; no response header is invented.
func TestSystemServiceModeHeaderWithBuiltDaemon(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "dibd")
	buildCLIFixture(t, binary, "../dibd")
	for _, protected := range []bool{false, true} {
		mode := "legacy"
		if protected {
			mode = "protected"
		}
		t.Run(mode, func(t *testing.T) {
			p := systemServiceFixture(t)
			root := filepath.Dir(p.dir)
			p.home, p.program, p.requireIncidentFloor = filepath.Join(root, "service-home"), binary, protected
			if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(p.plist()), 0o600); err != nil {
				t.Fatal(err)
			}
			var extra []string
			if protected {
				extra = []string{"-require-incident-floor"}
			}
			daemon := startSystemTestDaemon(t, binary, p.dir, root, extra...)
			defer daemon.stop(t)
			for _, path := range []string{"/api/board", "/mcp", "/livez"} {
				resp, err := daemon.client.Get(daemon.url + path)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.Header.Get(incidentfloor.ModeHeader) != "" || resp.Header.Get(incidentfloor.CustodyHeader) != "" {
					t.Errorf("unauthenticated %s exposed startup protection or custody", path)
				}
				if path == "/livez" {
					if resp.StatusCode != http.StatusOK {
						t.Errorf("public liveness no longer works: %d", resp.StatusCode)
					}
				} else if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
					t.Errorf("unauthenticated %s was not refused: %d", path, resp.StatusCode)
				}
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, daemon.url+"/api/board", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-Dibs-Local", daemon.secret)
			resp, err := daemon.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.Header.Get(incidentfloor.ModeHeader) != mode {
				t.Errorf("built daemon board mode: status=%d header=%q want=%q",
					resp.StatusCode, resp.Header.Get(incidentfloor.ModeHeader), mode)
			}
			wantCustody := ""
			if protected {
				wantCustody = "missing"
			}
			if got := resp.Header.Get(incidentfloor.CustodyHeader); got != wantCustody {
				t.Errorf("built daemon board custody: got=%q want=%q", got, wantCustody)
			}
			if runtime.GOOS == "darwin" {
				checkBuiltSystemModeDoctor(t, p, daemon, protected)
			}
		})
	}
}

func checkBuiltSystemModeDoctor(t *testing.T, p systemServicePlan, daemon *systemTestDaemon, protected bool) {
	t.Helper()
	reader, executable, identity := readSystemServiceJob, systemProcessExecutable, systemProcessIdentity
	t.Cleanup(func() {
		readSystemServiceJob, systemProcessExecutable, systemProcessIdentity = reader, executable, identity
	})
	readSystemServiceJob = func(label string, _ time.Duration) ([]byte, error) {
		if label != p.label() {
			return nil, errAppServiceNotLoaded
		}
		return systemLoadedFixture(p), nil
	}
	systemProcessExecutable = func(int) (string, error) { return p.program, nil }
	systemProcessIdentity = func(int) (systemServiceIdentity, error) {
		return systemServiceIdentity{}, errors.New("fixture: native account evidence not measured")
	}
	t.Setenv("DIBS_ADDR", daemon.url)
	out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
	var report doctorReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err, out)
	}
	want, level := "serving system daemon reports ordinary startup", "warning"
	if protected {
		want, level = "protected startup verified by the serving daemon", "ok"
	}
	found := false
	for _, check := range report.Checks {
		found = found || (check.Level == level && strings.Contains(check.What, want))
		if strings.Contains(check.What, "system startup protection differs") {
			t.Errorf("real matching daemon produced a protection mismatch: %+v", check)
		}
	}
	if !found {
		t.Errorf("system doctor did not observe built daemon mode %q: %s", want, out)
	}
}
