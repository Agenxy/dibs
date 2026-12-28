// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

func (f *nativeSystemFixture) installBackupPlan(t *testing.T) {
	t.Helper()
	args := []string{
		"-u", f.plan.user, "--", "/usr/bin/env", "-i", "HOME=" + f.plan.home, "DIBS_DIR=" + f.plan.dir,
		"PATH=/usr/bin:/bin", f.cli, "backup", "schedule", "--system-service", "--user", f.plan.user,
		"--group", f.plan.group, "--home", f.plan.home, "--dir", f.plan.dir,
		"--program", f.cli, "--log-dir", f.plan.logs, "--hour", "3", "--minute", "30",
	}
	cmd := procexec.Command(t.Context(), "/usr/sbin/runuser", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatal("real service-owner backup planner failed", err, stderr.String())
	}
	_, timerBlock, found := strings.Cut(stderr.String(), "--- TIMER BEGIN ---\n")
	timer, _, ended := strings.Cut(timerBlock, "--- TIMER END ---")
	if !found || !ended || !strings.Contains(timer, "OnCalendar=*-*-* 03:30:00") {
		t.Fatal("backup planner did not print its reviewed timer", stderr.String())
	}
	for suffix, body := range map[string][]byte{".service": stdout.Bytes(), ".timer": []byte(timer)} {
		path := filepath.Join("/etc/systemd/system", systemBackupLabel+suffix)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if t.Failed() {
				log, _ := procexec.Command(ctx, "/usr/bin/journalctl", "--system",
					"--unit="+systemBackupLabel+".service", "--no-pager", "--lines=80").CombinedOutput()
				t.Logf("disposable backup journal: %s", log)
			}
			out, err := procexec.Command(ctx, "/usr/bin/systemctl", "--system", "stop", systemBackupLabel+suffix).CombinedOutput()
			if err != nil {
				t.Errorf("stop exact fixture backup unit: %v %s", err, out)
			}
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
			_, _ = procexec.Command(ctx, "/usr/bin/systemctl", "--system", "daemon-reload").CombinedOutput()
		})
	}
	service := filepath.Join("/etc/systemd/system", systemBackupLabel+".service")
	timerFile := filepath.Join("/etc/systemd/system", systemBackupLabel+".timer")
	nativeFixtureCommand(t, "/usr/bin/systemd-analyze", "verify", service, timerFile)
	nativeFixtureCommand(t, "/usr/bin/systemctl", "--system", "daemon-reload")
	f.control(t, "start", systemBackupLabel+".timer")
	out := nativeFixtureCommand(t, "/usr/bin/systemctl", "--system", "is-active", systemBackupLabel+".timer")
	if strings.TrimSpace(string(out)) != "active" {
		t.Fatal("reviewed daily timer is not active", string(out))
	}
}
