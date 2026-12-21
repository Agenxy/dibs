// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupScheduleRunsOneUserCalendarJob(t *testing.T) {
	bin := "/tools/board & operator/dibs"
	dir := "/boards/$fleet & work"
	plist := backupLaunchAgent("test.dibs.backup", bin, dir, 3, 30)
	x := xml.NewDecoder(strings.NewReader(plist))
	for {
		if _, err := x.Token(); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
	}
	for _, needle := range []string{
		"fleet &amp; work", "board &amp; operator", "StartCalendarInterval",
		"<string>backup</string><string>run</string><string>--scheduled</string>",
		"<integer>3</integer>", "<integer>30</integer>",
	} {
		if !strings.Contains(plist, needle) {
			t.Fatalf("launchd job is missing %s", needle)
		}
	}
	service, timer := backupSystemdUnits(bin, dir, 3, 30)
	for _, needle := range []string{
		`Environment="DIBS_DIR=/boards/$fleet & work"`,
		`ExecStart="/tools/board & operator/dibs" backup run --scheduled`,
	} {
		if !strings.Contains(service, needle) {
			t.Fatalf("systemd job is missing %s", needle)
		}
	}
	if !strings.Contains(timer, "OnCalendar=*-*-* 03:30:00") || !strings.Contains(timer, "Persistent=true") {
		t.Fatal(timer)
	}
	for _, body := range []string{plist, service, timer} {
		for _, forbidden := range []string{"RunAtLoad", "KeepAlive", "mcp", "host-bridge"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("daily job unexpectedly includes %s", forbidden)
			}
		}
	}
}

func TestBackupDoctorReportsScheduledJobWithoutEnrollment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	board := t.TempDir()
	job := backupJobPath(board)
	if job == "" {
		t.Skip("no user backup service manager for this platform")
	}
	if err := os.MkdirAll(filepath.Dir(job), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := diagnosis{json: true}
	d.checkBackup(board, time.Now())
	if d.probs != 1 || len(d.checks) != 1 || !strings.Contains(d.checks[0].What, "signing key") {
		t.Fatalf("doctor omitted the unenrolled job: %+v", d.checks)
	}
}
