// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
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
		"<key>Umask</key><integer>63</integer>", "DIBS_SERVICE_LOG", "<string>/dev/null</string>",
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
		"UMask=0077", "Environment=DIBS_SERVICE_LOG=1",
	} {
		if !strings.Contains(service, needle) {
			t.Fatalf("systemd job is missing %s", needle)
		}
	}
	if !strings.Contains(timer, "OnCalendar=*-*-* 03:30:00") || !strings.Contains(timer, "Persistent=true") {
		t.Fatal(timer)
	}
	for _, body := range []string{plist, service, timer} {
		for _, forbidden := range []string{"RunAtLoad", "KeepAlive", "mcp", "host-bridge", "backup.log"} {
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

func TestBackupScheduleReplacesGeneratedUnitsAndPreservesEdits(t *testing.T) {
	for _, kind := range []string{"launchd", "systemd"} {
		t.Run(kind, func(t *testing.T) {
			const bin, dir, label = "/bin/dibs", "/tmp/private-profile", "org.agenxy.dibs.backup.fixture"
			render := func(hour, min int) string { return backupLaunchAgent(label, bin, dir, hour, min) }
			generated := func(old string) bool { return generatedLaunchBackup(old, render) }
			if kind == "systemd" {
				render = func(hour, min int) string {
					_, timer := backupSystemdUnits(bin, dir, hour, min)
					return timer
				}
				generated = func(old string) bool { return generatedBackupTimer(old, bin, dir) }
			}
			path := filepath.Join(t.TempDir(), "backup-unit")
			mustWrite := func(hour, min int) {
				t.Helper()
				if err := writeBackupUnit(path, render(hour, min), generated); err != nil {
					t.Fatal(err)
				}
			}
			read := func(path string) string {
				t.Helper()
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("unit path is not private: %v", err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			mustWrite(3, 30)
			mustWrite(4, 15)
			if read(path) != render(4, 15) || read(path+".replaced") != render(3, 30) {
				t.Fatal("first replacement did not preserve the original schedule")
			}
			mustWrite(2, 59)
			if read(path+".replaced") != render(4, 15) {
				t.Fatal("second replacement did not retain the preceding schedule")
			}
			tuned := render(2, 59) + "\n"
			if err := os.WriteFile(path, []byte(tuned), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := writeBackupUnit(path, render(6, 0), generated); err == nil || read(path) != tuned {
				t.Fatal("installer replaced a tuned unit")
			}
			if err := os.WriteFile(path, []byte(render(2, 59)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o622); err != nil {
				t.Fatal(err)
			}
			if err := writeBackupUnit(path, render(6, 0), generated); err == nil {
				t.Fatal("installer trusted a unit other accounts could write")
			}
		})
	}
}

func TestBackupScheduleReloadsAndConfirmsTheInstalledJob(t *testing.T) {
	var calls []string
	run := func(args ...string) error {
		calls = append(calls, strings.Join(args, " "))
		return nil
	}
	const target = "/fixture/LaunchAgents/dibs-backup.plist"
	if err := loadBackupLaunchAgent(run, "gui/501", "dibs-backup", target); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"print gui/501/dibs-backup", "bootout gui/501/dibs-backup",
		"bootstrap gui/501 " + target, "print gui/501/dibs-backup",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("launchd reload = %v", calls)
	}
	calls = nil
	if err := loadBackupTimer(run, "dibs-backup.timer"); err != nil {
		t.Fatal(err)
	}
	want = []string{
		"--user daemon-reload", "--user enable dibs-backup.timer",
		"--user restart dibs-backup.timer", "--user is-active --quiet dibs-backup.timer",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("systemd reload = %v", calls)
	}
	confirmErr := errors.New("service is not active")
	failConfirmation := func(args ...string) error {
		if args[1] == "is-active" {
			return confirmErr
		}
		return nil
	}
	if err := loadBackupTimer(failConfirmation, "dibs-backup.timer"); !errors.Is(err, confirmErr) {
		t.Fatalf("installer did not report failed activation: %v", err)
	}
}
