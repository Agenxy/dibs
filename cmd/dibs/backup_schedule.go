// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func backupSchedule(ctx context.Context, args []string) error {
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
	if _, err := boardbackup.ReadConfig(dir); err != nil {
		return fmt.Errorf("configure the backup before scheduling it: %w", err)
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

func installBackupLaunchAgent(ctx context.Context, bin, dir string, hour, minute int) error {
	target := backupJobPath(dir)
	if target == "" {
		return errors.New("cannot locate the user LaunchAgents directory")
	}
	label := strings.TrimSuffix(filepath.Base(target), ".plist")
	if err := writeBackupUnit(target, backupLaunchAgent(label, bin, dir, hour, minute)); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if procexec.Command(ctx, "launchctl", "print", domain+"/"+label).Run() != nil {
		if err := backupServiceCommand(ctx, "launchctl", "bootstrap", domain, target); err != nil {
			return err
		}
	}
	fmt.Printf("Enabled %s (%02d:%02d local time).\n", label, hour, minute)
	sayWhenTheUnitComesBack()
	return nil
}

func backupLaunchAgent(label, bin, dir string, hour, minute int) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>%s</string><string>backup</string><string>run</string><string>--scheduled</string></array>
  <key>EnvironmentVariables</key><dict><key>DIBS_DIR</key><string>%s</string></dict>
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, xmlText(label), xmlText(bin), xmlText(dir), hour, minute, xmlText(filepath.Join(dir, "backup.log")))
}

func installBackupTimer(ctx context.Context, bin, dir string, hour, minute int) error {
	target := backupJobPath(dir)
	unit := filepath.Base(target)
	servicePath := strings.TrimSuffix(target, ".timer") + ".service"
	service, timer := backupSystemdUnits(bin, dir, hour, minute)
	if err := writeBackupUnit(servicePath, service); err != nil {
		return err
	}
	if err := writeBackupUnit(target, timer); err != nil {
		return err
	}
	if err := backupServiceCommand(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if err := backupServiceCommand(ctx, "systemctl", "--user", "enable", "--now", unit); err != nil {
		return err
	}
	fmt.Printf("Enabled %s (%02d:%02d local time).\n", unit, hour, minute)
	sayWhenTheUnitComesBack()
	return nil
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

// Compare unchanged generated units so a failed supervisor load can be retried.
func writeBackupUnit(path, body string) error {
	existing, err := os.ReadFile(path) // #nosec G304 -- installer-owned unit location
	if err == nil && bytes.Equal(existing, []byte(body)) {
		return nil
	}
	return writeUnit(path, body)
}

func backupServiceCommand(ctx context.Context, name string, args ...string) error {
	output, err := procexec.Command(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", name, args, err, output)
	}
	return nil
}
