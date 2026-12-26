// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestProtectedSameComputerRebuildRequiresAnExplicitFreshGrant(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected rebuild requires private Unix authority")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	f := makeProtectedArchiveFixture(t, ctx, false)
	final := filepath.Join(privateDaemonFixtureDir(t), "replacement")
	cert := writeIncidentArtifact(t, f.enrollment)
	args := []string{
		"-dir", final, "-prepare-incident-restore", f.cold,
		"-custody-enrollment", cert, "-custodian-pin", f.custodyPin, "-same-computer-rebuild",
	}
	assertIncidentCommandRefusedOn(t, f.sourceHome, restoreFixtureTarget,
		"use ordinary replacement and name the retired installation in the fence reason", args...)

	home := f.sourceHome
	// In this fixture the old disk is still accessible, so we can also
	// exercise the guard against a still-running former writer.
	_, stop, _ := startRebuildFixtureWriter(t, f)
	assertIncidentCommandRefusedOn(t, home, restoreFixtureSource, "local writer may still serve", args...)
	stop()

	// Reuse independently retained machine authority, never the ID merely
	// copied in the archive.
	node := f.receipt.Cut.Node
	originalHost := hostidentity.Retained(f.source)
	if originalHost == "" {
		originalHost = node
	}
	bindRestoreFixtureHost(t, home, f.source, restoreFixtureSource, node, originalHost)
	raw := runOfflineIncidentFixture(t, home, restoreFixtureSource, args...)
	line, _, _ := bytes.Cut(raw, []byte{'\n'})
	request, err := incidentfloor.DecodeRestoreRequest(line)
	if err != nil {
		t.Fatal(err)
	}
	if request.Mode != incidentfloor.SameComputerRebuild || request.FormerMachine != request.Machine ||
		!request.ReuseHost || request.Host != originalHost {
		t.Fatalf("rebuild request did not name the original computer and verified host: %+v", request)
	}
	grant := f.authorize(t, ctx, request)
	file := writeIncidentArtifact(t, grant)
	restoreArgs := []string{"-dir", final, "-restore-incident-floor", file, "-restore-source", f.cold}
	_, stop, _ = startRebuildFixtureWriter(t, f)
	assertIncidentCommandRefusedOn(t, home, restoreFixtureSource, "local writer may still serve", restoreArgs...)
	stop()
	if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused rebuild created a final board: %v", err)
	}

	alternate := filepath.Join(privateDaemonFixtureDir(t), "alternate")
	args[1] = alternate
	raw = runOfflineIncidentFixture(t, home, restoreFixtureSource, args...)
	line, _, _ = bytes.Cut(raw, []byte{'\n'})
	other, err := incidentfloor.DecodeRestoreRequest(line)
	if err != nil || request.Installation == other.Installation || request.Challenge == other.Challenge {
		t.Fatalf("replacement path inherited the earlier challenge: %v", err)
	}
	assertIncidentCommandRefusedOn(t, home, restoreFixtureSource, "does not match this installation",
		"-dir", alternate, "-restore-incident-floor", file, "-restore-source", f.cold)

	runOfflineIncidentFixture(t, home, restoreFixtureSource, restoreArgs...)
	bootIncidentMachine(t, home, final, restoreFixtureSource, "", "-require-incident-floor")
	if current := hostidentity.Retained(final); current != originalHost {
		t.Fatalf("rebuild serves under %q, want signed host %q", current, originalHost)
	}
	// Even after removing an old data directory, its existing outside
	// authority is never an enrollment or challenge for a rebuild.
	if err := os.Rename(f.source, filepath.Join(t.TempDir(), "retired-board")); err != nil {
		t.Fatal(err)
	}
	args[1] = f.source
	out := assertIncidentCommandRefusedOn(t, home, restoreFixtureSource, "already has incident authority", args...)
	t.Logf("retired profile refused a new restore challenge: %s", out)
}

func startRebuildFixtureWriter(t *testing.T, f protectedArchiveFixture) (string, func(), func() string) {
	t.Helper()
	return qStartBoardCaptured(t, f.source, "HOME="+f.sourceHome, "DIBS_MACHINE_ID="+restoreFixtureSource,
		"DIBS_Q_PROTECTED=1", "PATH=/usr/bin:/bin")
}

func TestProtectedDaemonReportsCustodianEnrollmentOnTheWire(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected authority requires private Unix storage")
	}
	dir, home := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	bootIncidentMachine(t, home, dir, restoreFixtureSource, "", "-require-incident-floor")
	f := protectedArchiveFixture{source: dir, sourceHome: home}
	check := func(want string) {
		t.Helper()
		addr, stop, _ := startRebuildFixtureWriter(t, f)
		defer stop()
		// Test the serving path, not only the header helper. Withhold the
		// fixture authority after boot. The response must retain the
		// startup observation during this daemon's lifetime.
		record, err := filepath.Glob(filepath.Join(home, ".dibs-run", "incident-floors", "*.json"))
		if err != nil || len(record) != 1 {
			t.Fatalf("fixture outside authority: %v, %v", record, err)
		}
		parked := record[0] + ".fixture-hidden"
		if err := os.Rename(record[0], parked); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := os.Rename(parked, record[0]); err != nil {
				t.Errorf("restore fixture authority: %v", err)
			}
		}()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("X-Dibs-Local", qFixtureSecret)
		client := &http.Client{Transport: localtransport.RoundTripper(dir, localtransport.Local, nil), Timeout: 5 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if got := resp.Header.Get(incidentfloor.CustodyHeader); got != want {
			t.Fatalf("protected daemon reported custody %q, want %q", got, want)
		}
	}
	check("missing")
	cut := archiveFixtureCut(t, home, dir, restoreFixtureSource, "-incident-enrollment-cut")
	enrollFixtureCustody(t, home, dir, restoreFixtureSource, cut)
	check("enrolled")
}
