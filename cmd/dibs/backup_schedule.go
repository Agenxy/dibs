// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func backupSchedule(ctx context.Context, args []string) error {
	if slices.Contains(args, "--system-service") {
		return systemServiceCommand(args, true)
	}
	return installUserBackupSchedule(ctx, args)
}

func installUserBackupSchedule(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dibs backup schedule", flag.ContinueOnError)
	install := fs.Bool("install", false, "install and enable the daily job for this user")
	hour := fs.Int("hour", 3, "local hour")
	minute := fs.Int("minute", 30, "local minute")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*install || fs.NArg() != 0 || *hour < 0 || *hour > 23 || *minute < 0 || *minute > 59 {
		return errors.New("usage: dibs backup schedule --install [--hour 0..23 --minute 0..59]")
	}
	dir, err := filepath.Abs(paths.DataDir())
	if err != nil {
		return err
	}
	if err := checkUserBackupSchedule(dir); err != nil {
		return err
	}
	bin := self()
	for _, path := range []string{bin, dir} {
		if err := usableInAUnitFile(path); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		return installBackupLaunchAgent(ctx, bin, dir, *hour, *minute)
	case "linux":
		return installBackupTimer(ctx, bin, dir, *hour, *minute)
	default:
		return errors.New("daily backup scheduling requires launchd on macOS or systemd on Linux")
	}
}

func checkUserBackupSchedule(dir string) error {
	if err := refuseSystemServiceChange(dir, "dibs backup schedule --install"); err != nil {
		return err
	}
	if _, err := boardbackup.ReadConfig(dir); err != nil {
		return fmt.Errorf("configure the backup before scheduling it: %w", err)
	}
	return nil
}

func installBackupLaunchAgent(ctx context.Context, bin, dir string, hour, minute int) error {
	target := backupJobPath(dir)
	if target == "" {
		return errors.New("cannot locate the user LaunchAgents directory")
	}
	label := strings.TrimSuffix(filepath.Base(target), ".plist")
	render := func(hour, minute int) string { return backupLaunchAgent(label, bin, dir, hour, minute) }
	generated := func(old string) bool { return generatedLaunchBackup(old, render) }
	if err := writeBackupUnit(target, render(hour, minute), generated); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	run := func(args ...string) error { return backupServiceCommand(ctx, "launchctl", args...) }
	if err := loadBackupLaunchAgent(run, domain, label, target); err != nil {
		return err
	}

	fmt.Printf("Enabled %s (%02d:%02d local time).\n", label, hour, minute)
	sayWhenTheUnitComesBack()
	return nil
}

// Reinstall an owned generated job through its exact label. Rechecking on
// an explicit install also recovers after a previous interrupted reload.
func loadBackupLaunchAgent(run func(...string) error, domain, label, target string) error {
	job := domain + "/" + label
	if run("print", job) == nil {
		if err := run("bootout", job); err != nil {
			return err
		}
	}
	if err := run("bootstrap", domain, target); err != nil {
		return err
	}
	return run("print", job)
}

func generatedLaunchBackup(old string, render func(int, int) string) bool {
	const hourKey = "<key>Hour</key><integer>"
	const minuteKey = "</integer><key>Minute</key><integer>"
	_, calendar, ok := strings.Cut(old, hourKey)
	if !ok {
		return false
	}
	hourText, rest, ok := strings.Cut(calendar, minuteKey)
	if !ok {
		return false
	}
	minuteText, _, _ := strings.Cut(rest, "</integer>")
	hour, hourErr := strconv.Atoi(hourText)
	minute, minErr := strconv.Atoi(minuteText)
	return hourErr == nil && minErr == nil && hour >= 0 && hour < 24 && minute >= 0 && minute < 60 &&
		old == render(hour, minute)
}

func backupLaunchAgent(label, bin, dir string, hour, minute int) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>backup</string><string>run</string><string>--scheduled</string></array>
  <key>EnvironmentVariables</key>
  <dict><key>DIBS_DIR</key><string>%s</string><key>DIBS_SERVICE_LOG</key><string>1</string></dict>
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
  <key>Umask</key><integer>63</integer>
  <key>StandardOutPath</key><string>/dev/null</string>
  <key>StandardErrorPath</key><string>/dev/null</string>
</dict>
</plist>
`, xmlText(label), xmlText(bin), xmlText(dir), hour, minute)
}

func installBackupTimer(ctx context.Context, bin, dir string, hour, minute int) error {
	target := backupJobPath(dir)
	unit := filepath.Base(target)
	servicePath := strings.TrimSuffix(target, ".timer") + ".service"
	service, timer := backupSystemdUnits(bin, dir, hour, minute)
	if err := writeBackupUnit(servicePath, service, func(old string) bool { return old == service }); err != nil {
		return err
	}
	generated := func(old string) bool { return generatedBackupTimer(old, bin, dir) }
	if err := writeBackupUnit(target, timer, generated); err != nil {
		return err
	}
	run := func(args ...string) error { return backupServiceCommand(ctx, "systemctl", args...) }
	if err := loadBackupTimer(run, unit); err != nil {
		return err
	}

	fmt.Printf("Enabled %s (%02d:%02d local time).\n", unit, hour, minute)
	sayWhenTheUnitComesBack()
	return nil
}

func loadBackupTimer(run func(...string) error, unit string) error {
	for _, args := range [][]string{
		{"--user", "daemon-reload"},
		{"--user", "enable", unit},
		{"--user", "restart", unit},
		{"--user", "is-active", "--quiet", unit},
	} {
		if err := run(args...); err != nil {
			return err
		}
	}
	return nil
}

func generatedBackupTimer(old, bin, dir string) bool {
	_, line, ok := strings.Cut(old, "OnCalendar=*-*-* ")
	if !ok {
		return false
	}
	when, _, _ := strings.Cut(line, "\n")
	clock, err := time.Parse("15:04:05", when)
	if err != nil {
		return false
	}
	_, expected := backupSystemdUnits(bin, dir, clock.Hour(), clock.Minute())
	return old == expected
}

func backupJobPath(dir string) string {
	slug := bridgeUnitSlug(dir)
	switch runtime.GOOS {
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "LaunchAgents", "org.agenxy.dibs.backup."+slug+".plist")
		}
	case "linux":
		return filepath.Join(configHome(), "systemd", "user", "dibs-backup-"+slug+".timer")
	}
	return ""
}

func backupSystemdUnits(bin, dir string, hour, minute int) (string, string) {
	// Environment= expands specifiers but leaves dollar signs literal.
	environment := strings.ReplaceAll(systemdArg("DIBS_DIR="+dir), "$$", "$")
	service := fmt.Sprintf(`[Unit]
Description=Verify and store the daily Dibs backup

[Service]
Type=oneshot
UMask=0077
Environment=DIBS_SERVICE_LOG=1
Environment=%s
ExecStart=%s backup run --scheduled
`, environment, systemdArg(bin))
	timer := fmt.Sprintf(`[Unit]
Description=Run the daily Dibs backup

[Timer]
OnCalendar=*-*-* %02d:%02d:00
Persistent=true

[Install]
WantedBy=timers.target
`, hour, minute)
	return service, timer
}

// Refresh exactly generated files and retain the previous version. Both
// the unit and its backup are authority files, including during replacement.
func writeBackupUnit(path, body string, generated func(string) bool) error {
	before, err := readBackupUnit(path, generated)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		return atomicUnitFile(path, []byte(body))
	}
	if err != nil || bytes.Equal(before, []byte(body)) {
		return err
	}
	if err := unitIsWritable(path); err != nil {
		return err
	}
	previous := path + ".replaced"
	if _, err := readBackupUnit(previous, generated); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := atomicUnitFile(previous, before); err != nil {
		return err
	}
	current, err := readBackupUnit(path, generated)
	if err != nil || !bytes.Equal(current, before) {
		return errors.New("backup unit changed during refresh; preserve the edit and retry")
	}
	return atomicUnitFile(path, []byte(body))
}

func readBackupUnit(path string, generated func(string) bool) ([]byte, error) {
	if err := localtransport.AuthorityFile(path); err != nil {
		return nil, err
	}
	f, err := os.Open(path) // #nosec G304 -- verified per-user unit path.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit || !generated(string(body)) {
		return nil, fmt.Errorf("backup unit %s differs from the generated template; "+
			"preserve the edits before reconfiguring", path)
	}
	return body, nil
}

func backupServiceCommand(ctx context.Context, name string, args ...string) error {
	output, err := procexec.Command(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", name, args, err, output)
	}
	return nil
}
