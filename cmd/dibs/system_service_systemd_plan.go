// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
)

func (p *systemServicePlan) prepareLinuxPlan() error {
	if err := p.validateLinuxLayout(); err != nil {
		return err
	}
	if !p.backup {
		return nil
	}
	c, err := boardbackup.ReadConfig(p.dir)
	if err != nil {
		return fmt.Errorf("read existing Linux backup configuration (nothing installed): %w; "+
			"configure the SSH backup as the service account before printing its unit", err)
	}
	if err := p.checkLinuxBackupFiles(c); err != nil {
		return err
	}
	p.sshKey, p.knownHosts = c.SSHKey, c.KnownHosts
	return nil
}

func (p systemServicePlan) validateLinuxLayout() error {
	for _, path := range []string{p.home, p.dir, p.program, boardbackup.UpgradeStore(p.dir)} {
		if strings.Contains(path, ":") {
			return errors.New("linux system service bind paths cannot contain ':'; choose an unambiguous absolute path")
		}
	}
	if protectedHomePath(p.program) {
		return errors.New("linux system service program must be outside /home, /root and /run/user; " +
			"install the root-controlled pair under /usr/local or /opt")
	}
	for _, pair := range [][2]string{{p.home, p.dir}, {p.dir, p.home}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err == nil && filepath.IsLocal(rel) {
			return errors.New("linux service HOME and board must not contain one another; " +
				"keep incident authority outside board copies and the upgrade sibling's parent root-controlled")
		}
	}
	return nil
}

func (p systemServicePlan) checkLinuxBackupFiles(c boardbackup.TransferConfig) error {
	account, err := user.Lookup(p.user)
	if err != nil {
		return fmt.Errorf("backup service account not checked: %w; "+
			"prepare the dedicated account before printing its backup unit", err)
	}
	for _, path := range []string{c.SSHKey, c.KnownHosts} {
		if err := usableInAUnitFile(path); err != nil || strings.Contains(path, ":") {
			return fmt.Errorf("SSH key and known_hosts must be representable exact systemd bind paths: %q", path)
		}
		if err := systemNoAliasParents(path); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return fmt.Errorf("SSH key and known_hosts must be existing private regular files, mode 0600: %q", path)
		}
		uid, _, known := systemFileIDs(info)
		if !known || strconv.FormatUint(uint64(uid), 10) != account.Uid {
			return fmt.Errorf("SSH key or known_hosts is not owned by the reviewed service account: %q", path)
		}
	}
	return nil
}

func protectedHomePath(path string) bool {
	for _, parent := range []string{"/home", "/root", "/run/user"} {
		rel, err := filepath.Rel(parent, path)
		if err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}

// Environment and path directives expand specifiers, but not dollar variables.
// ExecStart has different expansion rules and must use systemdArg instead.
func systemdLiteral(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + strings.ReplaceAll(value, "%", "%%") + `"`
}

func (p systemServicePlan) systemUnit() string {
	var out strings.Builder
	metadata, _ := json.Marshal(p.linuxMetadata()) // only strings, booleans and integers
	fmt.Fprintf(&out, "%s%s\n", systemdPlanPrefix, metadata)
	fmt.Fprintf(&out, "[Unit]\nDescription=Dibs %s (dedicated system account)\n"+
		"StartLimitIntervalSec=60\nStartLimitBurst=5\n\n[Service]\n", p.logPrefix())
	kind := "exec"
	if p.backup {
		kind = "oneshot"
	}
	fmt.Fprintf(&out, "Type=%s\nUser=%s\nGroup=%s\nUMask=0077\n", kind, p.user, p.group)
	for _, value := range []string{"HOME=" + p.home, "DIBS_DIR=" + p.dir, "PATH=/usr/bin:/bin"} {
		fmt.Fprintf(&out, "Environment=%s\n", systemdLiteral(value))
	}
	args := p.arguments()
	for i, arg := range args {
		args[i] = systemdArg(arg)
	}
	fmt.Fprintf(&out, "ExecStart=%s\n", strings.Join(args, " "))
	if !p.backup {
		out.WriteString("Restart=on-failure\nRestartSec=5s\nTimeoutStopSec=90s\n")
	}
	out.WriteString("NoNewPrivileges=yes\nProtectSystem=strict\nProtectHome=tmpfs\nPrivateTmp=yes\n" +
		"CapabilityBoundingSet=\nAmbientCapabilities=\nStandardOutput=journal\nStandardError=journal\n")
	p.writeLinuxSandbox(&out)
	if !p.backup {
		out.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	}
	return out.String()
}

const systemdPlanPrefix = "# Dibs system plan v1: "

// A local generated-unit receipt, not a ledger or snapshot schema. Recognition
// re-renders and compares EVERY byte, so metadata cannot hide an extra directive.
type systemdPlanMetadata struct {
	User, Group, Home, Board, Program, Logs string
	SSHKey, KnownHosts                      string
	Backup, Protected                       bool
	Hour, Minute                            int
}

func (p systemServicePlan) linuxMetadata() systemdPlanMetadata {
	return systemdPlanMetadata{
		p.user, p.group, p.home, p.dir, p.program, p.logs,
		p.sshKey, p.knownHosts, p.backup, p.requireIncidentFloor, p.hour, p.minute,
	}
}

func (p systemServicePlan) writeLinuxSandbox(out *strings.Builder) {
	registry := filepath.Join(p.home, ".dibs-run")
	floor := filepath.Join(registry, "incident-floors")
	upgrade := boardbackup.UpgradeStore(p.dir)
	// Scheduled backup writes its lock, .backup-work, backup-status.json and
	// temporary plaintext verification stage inside the board. It never needs
	// writable incident authority or startup upgrade copies. Log to the journal.
	for _, path := range []string{p.dir, registry, floor, upgrade} {
		directive := "BindPaths"
		if p.backup && path != p.dir {
			directive = "BindReadOnlyPaths"
		}
		// No '-' prefix: a missing source (especially the outside floor) must
		// fail namespace setup, not create a fresh authority under an empty HOME.
		fmt.Fprintf(out, "%s=%s\n", directive, systemdLiteral(path))
		if !p.backup || path == p.dir {
			fmt.Fprintf(out, "ReadWritePaths=%s\n", systemdLiteral(path))
		}
	}
	if p.backup {
		for _, path := range []string{p.sshKey, p.knownHosts, "/usr/bin/ssh"} {
			fmt.Fprintf(out, "BindReadOnlyPaths=%s\n", systemdLiteral(path))
		}
	}
}

func (p systemServicePlan) systemTimer() string {
	return fmt.Sprintf("[Unit]\nDescription=Dibs daily backup\n\n[Timer]\n"+
		"OnCalendar=*-*-* %02d:%02d:00\nPersistent=yes\nUnit=%s.service\n\n[Install]\nWantedBy=timers.target\n",
		p.hour, p.minute, systemBackupLabel)
}
