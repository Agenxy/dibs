// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/bridgeoutage"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/notify"
	"github.com/agenxy/dibs/internal/privatelog"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestJoinedForwardOutageUsesSelectedTrust(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("Unix joined profiles")
	}
	for _, tc := range []string{"forward only", "no trust", "legacy receipt"} {
		t.Run(tc, func(t *testing.T) {
			dir := cliIPCProfile(t)
			t.Setenv("HOME", dir)
			t.Setenv("DIBS_DIR", dir)
			t.Setenv(boardPeerEnv, "")
			chain, ca := issuedChain(t, false, boardconfig.JoinTLSName)
			authority := serveChain(t, chain)
			t.Setenv("DIBS_ADDR", "https://"+authority)
			const host = "outage-trust-fixture"
			if err := os.WriteFile(filepath.Join(dir, joinedHostMode), []byte("joined\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			clock := &outageFakeClock{network: true}
			cleared := make(chan string, 1)
			inputs := &bridgeOutageInputs{
				clocks: clock.sample, network: clock.connected, after: clock.after,
				post: func(context.Context, string, notify.DeliveryReceipt) error {
					t.Error("a carried receipt allowed a duplicate outage notice")
					return nil
				},
				remove: func(binding string) notify.Cleanup {
					cleared <- binding
					return notify.Cleanup{}
				},
			}
			start := func() *bridgeOutage {
				return newBridgeOutage(t.Context(), dir, "https://"+authority, host, inputs)
			}
			if tc == "no trust" {
				monitor := start()
				defer monitor.close()
				if monitor != nil {
					t.Fatal("untrusted joined profile acquired an outage monitor")
				}
				return
			}
			if tc == "legacy receipt" {
				_, other := issuedChain(t, false)
				body := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
				body = append(body, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.Raw})...)
				if err := os.WriteFile(filepath.Join(dir, "trusted-certs.pem"), body, 0o600); err != nil {
					t.Fatal(err)
				}
				legacy := start()
				if legacy == nil {
					t.Fatal("legacy profile setup did not acquire a monitor")
				}
				claimed, err := legacy.store.Claim()
				legacy.close()
				if err != nil || !claimed {
					t.Fatalf("could not seed the legacy receipt: %t, %v", claimed, err)
				}
			}
			if _, err := trustPinned(dir, authority, keyPin(ca)); err != nil {
				t.Fatal("install scoped trust through the join TLS path:", err)
			}
			monitor := start()
			defer monitor.close()
			if monitor == nil {
				t.Fatal("joined forward with verified scoped trust has no outage monitor")
			}
			record, err := monitor.store.Load()
			if err != nil || record.Attempted != (tc == "legacy receipt") {
				t.Fatalf("outage history: attempted=%t error=%v", record.Attempted, err)
			}
			if tc == "legacy receipt" {
				previous, err := bridgeoutage.Inspect(dir)
				if err != nil || previous.Binding == monitor.store.Binding {
					t.Fatalf("monitor still uses the general trust instead of the selected forward CA: %v", err)
				}
				claimed, err := monitor.store.Claim()
				if err != nil || claimed || !monitor.state.Latched {
					t.Fatalf("legacy attempt was not carried across the binding change: %t, %v", claimed, err)
				}
				monitor.observe(bridgeoutage.Lost)
				clock.advance(bridgeoutage.Grace, 0)
				monitor.observe(bridgeoutage.Activity)
				clock.advance(bridgeoutage.Grace, 0)
				monitor.observe(bridgeoutage.Activity)
				select {
				case binding := <-cleared:
					if binding != previous.Binding {
						t.Error("stable recovery withdrew a different notice")
					}
				case <-time.After(3 * time.Second):
					t.Fatal("stable recovery did not withdraw the old notice")
				}
				record, err := bridgeoutage.Inspect(dir)
				if err != nil || record.Attempted || record.Binding != monitor.store.Binding {
					t.Fatalf("stable recovery did not rebind the receipt: %+v, %v", record, err)
				}
			}
		})
	}
}

func TestHostHumanAvailabilityLogsChangesAndRecovery(t *testing.T) {
	var log bytes.Buffer
	original := slog.Default()
	t.Cleanup(func() { slog.SetDefault(original) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	var reason string
	available := hostHumanAvailability(func(context.Context) (bool, string) { return reason == "", reason })
	for _, observation := range []string{"", "disabled", "disabled", "missing", "missing", "", "", "missing"} {
		reason = observation
		if available(t.Context()) != (reason == "") {
			t.Fatal("logging changed the availability decision")
		}
	}
	if strings.Count(log.String(), "reason=disabled") != 1 ||
		strings.Count(log.String(), "reason=missing") != 2 ||
		strings.Count(log.String(), "is available again") != 1 {
		t.Errorf("incorrect presenter state transitions: %s", &log)
	}
}

func TestHostHumanAvailabilityLogsAnUnchangedReasonOnce(t *testing.T) {
	switch runtime.GOOS {
	case "linux":
		t.Setenv("DISPLAY", ":dibs-fixture")
	case "darwin":
		out, err := procexec.Command(t.Context(), "/bin/launchctl", "managername").Output()
		if err != nil || strings.TrimSpace(string(out)) != "Aqua" {
			t.Skip("Aqua is unavailable")
		}
	default:
		t.Skip("no GUI presenter on this platform")
	}
	dir := cliIPCProfile(t)
	t.Setenv("HOME", dir)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_NOTIFY", "off")
	if err := os.WriteFile(filepath.Join(dir, joinedHostMode), []byte("joined\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	original := slog.Default()
	t.Cleanup(func() { slog.SetDefault(original) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	ui := defaultBridgeHumanUI()
	for range 3 {
		if ui.available(t.Context()) {
			t.Fatal("fixture presenter is unexpectedly available")
		}
	}
	if n := strings.Count(log.String(), "has no human presenter"); n != 1 {
		t.Errorf("unchanged reason logged %d times, want once: %s", n, &log)
	}
}

func TestHostBridgeRotatesInheritedServiceLog(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("Unix service descriptors")
	}
	if os.Getenv("DIBS_TEST_BRIDGE_LOG_CHILD") == "1" {
		configureBridgeLog()
		if err := os.Stdout.Truncate(privatelog.ThresholdBytes + 1); err != nil {
			t.Fatal(err)
		}
		slog.Info("managed threshold check")
		if _, err := fmt.Fprintln(os.Stderr, "raw after rotation"); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := cliIPCProfile(t)
	path := filepath.Join(dir, "host-bridge.log")
	inherited, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inherited.Close() }()
	if err := inherited.Truncate(privatelog.ThresholdBytes + 1); err != nil {
		t.Fatal(err)
	}
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestHostBridgeRotatesInheritedServiceLog$")
	cmd.Env = append(os.Environ(), "HOME="+dir, "DIBS_DIR="+dir, "DIBS_SERVICE_LOG=", "DIBS_TEST_BRIDGE_LOG_CHILD=1")
	cmd.Stdout, cmd.Stderr = inherited, inherited
	if err := cmd.Run(); err != nil {
		t.Fatal("bridge log subprocess:", err)
	}
	for _, suffix := range []string{".1", ".2"} {
		old, err := os.Lstat(path + suffix)
		if err != nil || old.Size() <= privatelog.ThresholdBytes || old.Mode().Perm() != 0o600 {
			t.Errorf("expected a private archive for %s: %v, %v", suffix, old, err)
		}
	}
	current, err := os.Lstat(path)
	if err != nil || current.Size() > 4096 || current.Mode().Perm() != 0o600 {
		t.Fatalf("expected a fresh private bridge log: %v, %v", current, err)
	}
	body, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(body, []byte("raw after rotation")) {
		t.Fatalf("raw stderr did not follow the new bridge log: %q, %v", body, err)
	}
}
