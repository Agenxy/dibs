// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

const (
	systemServiceLabel = "org.agenxy.dibs.system"
	systemBackupLabel  = "org.agenxy.dibs.backup.system"
)

type systemServicePlan struct {
	user, group, home, dir, program, logs string
	backup                                bool
	requireIncidentFloor                  bool
	hour, minute                          int
	sshKey, knownHosts                    string
}

const systemServiceHelp = `Print a macOS LaunchDaemon or Linux systemd system-service plan; change nothing.

  dibs configure --system-service --user NAME --group NAME --home ABSOLUTE
    --dir ABSOLUTE --program ABSOLUTE_DIBD --log-dir ABSOLUTE [--require-incident-floor]
  dibs backup schedule --system-service --user NAME --group NAME --home ABSOLUTE
    --dir ABSOLUTE --program ABSOLUTE_DIBS --log-dir ABSOLUTE [--hour 3 --minute 30]

The native unit goes to stdout. Prerequisites and exact admin commands go to stderr.
Linux backup plans read the existing backup configuration and SSH key path metadata
to bind only those read-only files; they refuse missing or unsafe configuration.
All paths and the dedicated non-admin account are explicit. Nothing on this
computer is installed, stopped or created. An administrator must review
the plan, prepare private storage, verify the account and install it. See
docs/HUB-MOVE.md and docs/BACKUP.md for update, rollback and qualification.
`

func systemServiceCommand(args []string, backup bool) error {
	p, help, err := parseSystemServicePlan(args, backup)
	if err != nil {
		return err
	}
	if help {
		fmt.Print(systemServiceHelp)
		return nil
	}
	if runtime.GOOS == "linux" {
		if err := p.prepareLinuxPlan(); err != nil {
			return err
		}
		fmt.Print(p.systemUnit())
		fmt.Fprint(os.Stderr, p.linuxInstructions())
		return nil
	}
	fmt.Print(p.plist())
	fmt.Fprint(os.Stderr, p.instructions())
	return nil
}

func parseSystemServicePlan(args []string, backup bool) (systemServicePlan, bool, error) {
	p := systemServicePlan{backup: backup}
	fs := flag.NewFlagSet("dibs system-service plan", flag.ContinueOnError)
	mode := fs.Bool("system-service", false, "print a native system service; never install it")
	help := false
	fs.BoolVar(&help, "help", false, "show the print-only contract")
	fs.BoolVar(&help, "h", false, "show the print-only contract")
	fs.StringVar(&p.user, "user", "", "dedicated non-admin service account")
	fs.StringVar(&p.group, "group", "", "dedicated service group")
	fs.StringVar(&p.home, "home", "", "absolute service home")
	fs.StringVar(&p.dir, "dir", "", "absolute existing board folder")
	fs.StringVar(&p.program, "program", "", "absolute root-controlled program")
	fs.StringVar(&p.logs, "log-dir", "", "absolute private service log folder")
	if backup {
		fs.IntVar(&p.hour, "hour", 3, "local hour, 0..23")
		fs.IntVar(&p.minute, "minute", 30, "local minute, 0..59")
	} else {
		fs.BoolVar(&p.requireIncidentFloor, "require-incident-floor", false,
			"require protected startup; does not convert an existing board")
	}
	if err := fs.Parse(args); err != nil {
		return p, false, err
	}
	if !*mode || fs.NArg() != 0 {
		return p, false, errors.New("use --system-service with named flags only; see --system-service --help")
	}
	if help {
		return p, true, nil
	}
	return p, false, p.validate()
}

var serviceAccountName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)

func (p systemServicePlan) validate() error {
	for _, name := range []string{p.user, p.group} {
		if !serviceAccountName.MatchString(name) || slices.Contains([]string{"root", "admin", "wheel"}, name) {
			return errors.New("--user and --group must name a dedicated non-admin account/group, " +
				"not root, admin or wheel; actual membership is NOT checked")
		}
	}
	if err := validateSystemServicePaths(p.home, p.dir, p.program, p.logs); err != nil {
		return err
	}
	if err := p.validateOwnershipLayout(); err != nil {
		return err
	}
	if p.backup && (p.hour < 0 || p.hour > 23 || p.minute < 0 || p.minute > 59) {
		return errors.New("backup hour must be 0..23 and minute 0..59")
	}
	return nil
}

func validateSystemServicePaths(paths ...string) error {
	seen := map[string]bool{}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(filepath.Separator) {
			return fmt.Errorf("home, dir, program and log-dir must be absolute clean non-root paths: %q", path)
		}
		if err := usableInAUnitFile(path); err != nil {
			return err
		}
		if seen[path] {
			return errors.New("home, board, program and log folder must be distinct; see the admin preparation checklist")
		}
		seen[path] = true
	}
	return nil
}

func (p systemServicePlan) validateOwnershipLayout() error {
	for _, ownerDir := range []string{p.home, p.dir} {
		for _, protected := range []string{p.program, p.logs} {
			rel, err := filepath.Rel(ownerDir, protected)
			if err == nil && filepath.IsLocal(rel) {
				return errors.New("root-controlled program and logs cannot be under the service-owned home or board")
			}
		}
	}
	for _, dir := range []string{p.home, p.dir, p.logs} {
		rel, err := filepath.Rel(p.program, dir)
		if err == nil && filepath.IsLocal(rel) {
			return errors.New("the program is a file, not an ancestor of home, board or logs")
		}
	}
	return nil
}

func (p systemServicePlan) label() string {
	if p.backup {
		return systemBackupLabel
	}
	return systemServiceLabel
}

func (p systemServicePlan) logPrefix() string {
	if p.backup {
		return "backup"
	}
	return "server"
}

func (p systemServicePlan) arguments() []string {
	if p.backup {
		return []string{p.program, "backup", "run", "--scheduled"}
	}
	args := []string{p.program, "-dir", p.dir}
	if p.requireIncidentFloor {
		args = append(args, "-require-incident-floor")
	}
	return args
}

func (p systemServicePlan) plist() string {
	var args strings.Builder
	for _, a := range p.arguments() {
		fmt.Fprintf(&args, "<string>%s</string>", xmlText(a))
	}
	trigger := "<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>"
	if p.backup {
		trigger = fmt.Sprintf("<key>StartCalendarInterval</key><dict>"+
			"<key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>", p.hour, p.minute)
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>UserName</key><string>%s</string>
  <key>GroupName</key><string>%s</string>
  <key>ProgramArguments</key><array>%s</array>
  <key>EnvironmentVariables</key><dict>
    <key>HOME</key><string>%s</string>
    <key>DIBS_DIR</key><string>%s</string>
    <key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string>
    <key>DIBS_SERVICE_LOG</key><string>1</string>
  </dict>
  %s
  <key>Umask</key><integer>63</integer>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, xmlText(p.label()), xmlText(p.user), xmlText(p.group), args.String(), xmlText(p.home), xmlText(p.dir),
		trigger, xmlText(filepath.Join(p.logs, p.logPrefix()+".stdout.log")),
		xmlText(filepath.Join(p.logs, p.logPrefix()+".stderr.log")))
}
