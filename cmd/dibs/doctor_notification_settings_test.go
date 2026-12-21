// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

// The private copied test binary is the helper, requiring no interpreter or
// PATH dependency on the hosted Mac. The marker proves the real subprocess ran.
func notificationSettingsHelper() int {
	if len(os.Args) == 2 && os.Args[1] == "--broker-status" {
		_, _ = os.Stdout.WriteString(`{"held":false,"pids":[]}`)
		return 0
	}
	if os.Getenv("DIBS_SETTINGS_HELPER_MODE") == "doctor" {
		if len(os.Args) != 2 || os.Args[1] != "--status" {
			return 3 // A new positional flag could post on an old helper.
		}
		if err := os.WriteFile(os.Getenv("DIBS_SETTINGS_HELPER_MARKER"), []byte("status"), 0o600); err != nil {
			return 4
		}
		mode := os.Getenv("DIBS_SETTINGS_GUARD_MODE")
		if os.Getenv("DIBS_NOTIFY_PROMPT_V1") == "1" && mode != "old" && mode != "malformed" {
			_, _ = os.Stdout.WriteString(`{"reply":1}`)
			return 0
		}
		switch {
		case mode == "old" || os.Getenv("DIBS_NOTIFY_SETTINGS_V1") != "1":
			_, _ = os.Stdout.WriteString("authorized\n")
		case mode == "malformed":
			_, _ = os.Stdout.WriteString(`{"version":1,"alert_style":42}`)
		default:
			_, _ = os.Stdout.WriteString(os.Getenv("DIBS_SETTINGS_GUARD_VALUE"))
		}
		return 0
	}
	if len(os.Args) != 2 || os.Args[1] != "--broker" {
		return 3
	}
	output := json.NewEncoder(os.Stdout)
	_ = output.Encode(map[string]any{"v": 1, "event": "ready"})
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var frame struct {
			V        int `json:"v"`
			Type, ID string
			Buttons  []string
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.V != 1 || frame.Type != "post" || frame.ID != "dibs.msg.fixture-node.7" || len(frame.Buttons) != 3 {
			return 3
		}
		if err := os.WriteFile(os.Getenv("DIBS_SETTINGS_HELPER_MARKER"), []byte("posted"), 0o600); err != nil {
			return 4
		}
		const receipt = `{"state":"posted","settings":{"version":1,"authorization_status":"authorized","alert_style":"banner","alert_setting":"enabled","notification_center_setting":"enabled","lock_screen_setting":"enabled","time_sensitive_setting":"not-supported","focus":{"authorization":"not-determined","observable":false}},"interruption_level":"timeSensitive"}`
		var value map[string]any
		if json.Unmarshal([]byte(receipt), &value) != nil {
			return 5
		}
		_ = output.Encode(map[string]any{"v": 1, "id": frame.ID, "event": "posted", "receipt": value})
		time.Sleep(300 * time.Millisecond)
		_ = output.Encode(map[string]any{"v": 1, "id": frame.ID, "event": "action", "action": "Later"})
	}
	return 0
}

// Drive doctor's actual notification check, installed-helper lookup and status
// subprocess. An old helper must never be given an unknown positional flag.
func TestDoctorMeasuresNativeNotificationSettings(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native macOS notification settings")
	}
	if os.Getenv("DIBS_SETTINGS_DOCTOR_DRIVER") == "1" {
		t.Setenv("DIBS_SETTINGS_HELPER_MODE", "doctor")
		for _, tc := range []struct {
			name, style, sensitive, want string
			warn                         bool
		}{
			{"banner", "banner", "enabled", "Dibs approval requests appear as banners and vanish.", true},
			{"silent", "none", "enabled", "System Settings > Notifications > Dibs > Alerts", true},
			{"disabled-sensitive", "alert", "disabled", "Time Sensitive", true},
			{"unprovisioned", "alert", "not-supported", "this build has no Time Sensitive entitlement", false},
			{"old-helper", "old", "enabled", "settings are unknown", true},
			{"malformed-helper", "malformed", "enabled", "settings are unknown", true},
			{"denied", "denied", "enabled", "agents cannot reach you by notification", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				settings := map[string]any{
					"version": 1, "authorization_status": "authorized", "alert_style": tc.style,
					"alert_setting": "enabled", "notification_center_setting": "enabled",
					"lock_screen_setting": "enabled", "time_sensitive_setting": tc.sensitive,
					"focus": map[string]any{"authorization": "not-determined", "observable": false},
				}
				if tc.name == "denied" {
					settings["authorization_status"] = "denied"
				}
				raw, err := json.Marshal(settings)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv("DIBS_SETTINGS_GUARD_VALUE", string(raw))
				t.Setenv("DIBS_SETTINGS_GUARD_MODE", tc.style)
				marker := filepath.Join(t.TempDir(), "helper-executed")
				t.Setenv("DIBS_SETTINGS_HELPER_MARKER", marker)
				var lines []string
				line := func(s string) { lines = append(lines, s) }
				warned := false
				notes := 0
				checkNotificationRoute(line, func(s string) { notes++; line(s) },
					func(what, fix string) { warned = true; lines = append(lines, what, fix) })
				if data, err := os.ReadFile(marker); err != nil || string(data) != "status" {
					t.Fatalf("setup: actual private status helper did not execute: %s %v", data, err)
				}
				got := strings.Join(lines, "\n")
				if warned != tc.warn {
					t.Fatalf("actual doctor warning=%t, want %t: %s", warned, tc.warn, got)
				}
				if tc.name == "unprovisioned" && notes != 1 {
					t.Fatalf("standing provisioning/Focus limits must be a single informational note: %s", got)
				}
				if !strings.Contains(got, tc.want) {
					t.Fatalf("actual doctor lacks %q: %s", tc.want, got)
				}
				if tc.style == "old" && !strings.Contains(got, "typed replies are unavailable") {
					t.Fatalf("old helper has no stale reply warning: %s", got)
				}
				if tc.style != "old" && tc.style != "malformed" && tc.style != "denied" && !strings.Contains(got, "Focus is not observable") {
					t.Fatalf("ungranted Focus was not retained as unknown: %s", got)
				}
			})
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// No .test suffix: the child uses a private fixture helper; the production
	// test-notification guard correctly refuses a normal test binary.
	driver := filepath.Join(dir, "settings-driver")
	if err := os.WriteFile(driver, bytes, 0o700); err != nil {
		t.Fatal(err)
	}
	testexec.PrepareExecutable(t, exec.Command(driver, "--dibs-test-prepare"))
	helper := filepath.Join(dir, "Dibs.app", "Contents", "MacOS", "dibs-notify")
	if err := os.MkdirAll(filepath.Dir(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	writeNativeFixtureHelper(t, helper)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, driver, "-test.run=^TestDoctorMeasuresNativeNotificationSettings$") // #nosec G204 -- private copy of this test binary
	cmd.Env = append(os.Environ(), "DIBS_SETTINGS_DOCTOR_DRIVER=1", "DIBS_NOTIFY=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("real doctor notification route: %v\n%s", err, out)
	}
}

// The relay invokes actual humanask/notifier code with its private helper, then
// reports through the production HTTP client. A hand-called receipt callback
// would not catch the presenter failing to connect these two halves.
func TestRelayCarriesThePostingHelpersActualSettings(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native macOS relay presenter")
	}
	if os.Getenv("DIBS_SETTINGS_RELAY_DRIVER") == "1" {
		t.Setenv("DIBS_NOTIFY", "")
		dir := cliIPCProfile(t)
		t.Setenv("DIBS_DIR", dir)
		t.Setenv("DIBS_SETTINGS_HELPER_MODE", "relay")
		marker := filepath.Join(t.TempDir(), "helper-executed")
		t.Setenv("DIBS_SETTINGS_HELPER_MARKER", marker)
		var mu sync.Mutex
		var receipts []map[string]any
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/human/delivery", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer fixture-session" {
				t.Error("receipt lost authenticated relay session")
			}
			var data map[string]any
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
			}
			mu.Lock()
			receipts = append(receipts, data)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		})
		srv := newLocalTestServer(t, dir, mux)
		defer srv.Close()
		r := newRelay(srv.URL, relayState{Key: "fixture-key", Node: "fixture-node"}, &fakeSigner{}, humanask.Ask)
		r.session = "fixture-session"
		r.handle(engine.HumanNotice{Serial: 7, Type: "request", From: "sender", Body: "private relay settings fixture"})
		if data, err := os.ReadFile(marker); err != nil || string(data) != "posted" {
			t.Fatalf("setup: actual private posting helper did not execute: %s %v", data, err)
		}
		mu.Lock()
		defer mu.Unlock()
		for _, data := range receipts {
			if data["state"] != "posted" {
				continue
			}
			settings, ok := data["settings"].(map[string]any)
			if !ok || settings["alert_style"] != "banner" || data["interruption_level"] != "timeSensitive" {
				t.Fatalf("actual relay presenter lost posting helper settings: %v", data)
			}
			return
		}
		t.Fatalf("actual relay presenter never reported OS acceptance: %v", receipts)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	driver := filepath.Join(dir, "settings-relay-driver")
	if err := os.WriteFile(driver, bytes, 0o700); err != nil {
		t.Fatal(err)
	}
	testexec.PrepareExecutable(t, exec.Command(driver, "--dibs-test-prepare"))
	helper := filepath.Join(dir, "Dibs.app/Contents/MacOS/dibs-notify")
	if err := os.MkdirAll(filepath.Dir(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	writeNativeFixtureHelper(t, helper)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, driver, "-test.run=^TestRelayCarriesThePostingHelpersActualSettings$") // #nosec G204 -- private copy of this test binary, fixture helper
	cmd.Env = append(os.Environ(), "DIBS_SETTINGS_RELAY_DRIVER=1", "DIBS_NOTIFY=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("actual relay producer wiring: %v\n%s", err, out)
	}
}
