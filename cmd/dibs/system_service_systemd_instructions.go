// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
)

func (p systemServicePlan) linuxInstructions() string {
	var out strings.Builder
	label := p.label() + ".service"
	file := shellArg(label)
	target := shellArg(filepath.Join("/etc/systemd/system", label))
	fmt.Fprintf(&out, `
PRINT ONLY. Nothing was installed, stopped, created or changed.
Save stdout as %s. Review it before any administrator runs a command below.
Daemon account/path ownership, ACLs and installed units are NOT checked here.
The backup planner reads existing configuration and checks its exact SSH file paths.

ADMIN PREREQUISITES (not an installation):
  Use a dedicated non-root account %s, group %s, with no login shell/password,
  no sudo policy, no privileged supplementary groups and no other workload.
  Program %s and its matching sibling CLI/daemon must be root-controlled regular
  executables; EVERY ancestor must be root-controlled, with no symlinks or ACL
  write access for this account. Do not put the programs under /home, /root or
  /run/user: ProtectHome hides them. Verify installed release digests first.
  HOME %s must be persistent, private and outside the board %s.
  The --log-dir input %s is retained for Mac command parity; Linux uses the journal,
  not files there. Configure bounded journald SystemMaxUse/RuntimeMaxUse as admin.
  Root and anyone with sudo remain outside this protection boundary.
  Do not use --service or a user timer for this same board. Stop/remove the old
  user unit first, check its loaded state as its owning user and prove no writer
  holds this board. A board lock is a last fence, not proof of one supervisor.
`, file, p.user, p.group, shellArg(p.program), shellArg(p.home), shellArg(p.dir), shellArg(p.logs))
	p.writeLinuxDirectories(&out)
	fmt.Fprintf(&out, `
ADMIN COMMANDS ONLY (not executed by Dibs):
  Require both absent (including dangling symlinks):
    /usr/bin/test ! -e %s
    /usr/bin/test ! -L %s
  Inspect: systemctl --system show %s -p LoadState -p FragmentPath -p ActiveState -p MainPID -p DropInPaths
    Continue only on explicit LoadState=not-found AND MainPID=0. Unknown/unreadable
    state is NOT proof of absence. Refuse unexpected drop-ins or another unit owner.
  Validate reviewed file: systemd-analyze verify %s
  Install: sudo /usr/bin/install -o root -g root -m 0644 %s %s
  Compare exact reviewed/installed bytes (exit 0 required): /usr/bin/cmp -s %s %s
  Reload: sudo systemctl --system daemon-reload
  Inspect effective properties before starting; unknown directives are a failure.
`, target, target, file, file, file, target, file, target)
	p.writeLinuxLifecycle(&out)
	return out.String()
}

func (p systemServicePlan) writeLinuxDirectories(out *strings.Builder) {
	floor := filepath.Join(p.home, ".dibs-run", "incident-floors")
	fmt.Fprintln(out, "\nREQUIRED PERSISTENT DIRECTORIES (prepare BEFORE start):")
	for _, path := range []string{p.home, p.dir, filepath.Dir(floor), floor, boardbackup.UpgradeStore(p.dir)} {
		fmt.Fprintf(out, "  Inspect exact path and EVERY ancestor for symlinks/ACLs: /usr/bin/stat %s\n", shellArg(path))
		fmt.Fprintf(out, "  Only if missing, after inspection: sudo /usr/bin/install -d -o %s -g %s -m 0700 %s\n",
			shellArg(p.user), shellArg(p.group), shellArg(path))
	}
	fmt.Fprintln(out, `  Inspect again: every entry must be a real 0700 directory owned by the service
  account, with no extra ACL access. Never follow or replace an existing symlink.
  Bind mounts have NO missing-source exemption: a missing floor folder must fail
  startup visibly, not conceal the real registry and initialize fresh authority.
  /home, /root and /run/user are masked with ProtectHome=tmpfs; exact service paths
  are bound back. For HOME elsewhere, ProtectSystem=strict keeps other paths read-only.
  The outside floor stays outside every board copy. Preserve its real contents.
  The root-controlled parent of the upgrade sibling must be readable/searchable,
  NOT writable by the service account. Do not create arbitrary extra allowlists.
  Daemon startup writes the sibling via prepareUpgradeStartup -> protectStartupCut
  -> boardbackup.SaveStartupUpgradeCut -> SaveUpgradeCut, and prunes old cuts.
  Backups write the board lock, .backup-work, backup-status.json and temporary
  verification stage there; incident floor and upgrade copies remain read-only.
  DIBS_SERVICE_LOG is intentionally absent: backup output goes to the journal.`)
	if p.requireIncidentFloor {
		fmt.Fprintln(out, `
PROTECTED STARTUP, before enabling the service:
  Existing boards must be already protected. This flag never converts one.
  Follow docs/HUB-MOVE.md offline: source incident-cut, independently signed
  enrollment installed on the stopped destination, then convert-incident-floor.
  Verify with dibd -check -require-incident-floor as the service account with this
  exact HOME. Never add -relocate to the service or manufacture a source receipt
  by starting a copied ordinary board. New empty boards initialize once; stop
  before accepting data, take incident-enrollment-cut, enroll offline custody,
  install its signed enrollment, restart protected and verify a real backup.`)
	}
}

func (p systemServicePlan) writeLinuxLifecycle(out *strings.Builder) {
	unit := p.label() + ".service"
	if p.backup {
		fmt.Fprintf(out, "\nSeparately save this exact timer block as %s.timer (NOT in the service file):\n"+
			"--- TIMER BEGIN ---\n%s--- TIMER END ---\n", p.label(), p.systemTimer())
		fmt.Fprintf(out, "Validate both files with systemd-analyze verify. "+
			"Install the timer root:root 0644 at /etc/systemd/system/%s.timer; "+
			"compare exact bytes, then daemon-reload.\n", p.label())
		unit = p.label() + ".timer"
	}
	fmt.Fprintf(out, `  Enable at boot and start: sudo systemctl --system enable --now %s
  Inspect: systemctl --system status %s
  Inspect logs: journalctl --system --unit=%s.service
  Stop and prevent next boot/calendar start: sudo systemctl --system disable --now %s
`, shellArg(unit), shellArg(unit), p.label(), shellArg(unit))
	if p.backup {
		fmt.Fprintf(out, "  Also stop an in-flight backup: sudo systemctl --system stop %s.service\n", p.label())
	}
	fmt.Fprintf(out, `  Verify stopped: systemctl --system is-active %s.service
    Require explicit inactive AND show MainPID=0; an arbitrary failure is not proof.
  After stop/absence proof only: remove the exact reviewed service%s file(s) from
  /etc/systemd/system, then sudo systemctl --system daemon-reload. Keep board,
  floor, upgrade copies, keys, binaries and archives. Never recursively delete HOME.

UPGRADE / rollback (administrator only; not done by this renderer):
  Read docs/HUB-MOVE.md. Check the exact candidate against this board BEFORE stop.
  Stop the backup timer and in-flight job, then disable/stop the daemon unit.
  Confirm MainPID=0, inactive state and no board-lock owner. Save the whole stopped
  board including serving-build.json and record hashes; preserve the outside floor.
  Check the candidate again on the stopped state, swap only the verified root-owned
  matching CLI/daemon pair, recheck unit bytes/drop-ins, daemon-reload and start.
  Authenticate the board and run doctor as the service account with its exact HOME.
  Only then re-enable backup. For rollback preserve the newer cold board and restore
  the WHOLE verified old stopped board and matching build, never only its ledger.
  A unit file or successful start is NOT boot, crash, shutdown, network, remote wake
  or backup acceptance. Measure each on an isolated host; volume unlock is separate.
`, p.label(), map[bool]string{false: "", true: " and timer"}[p.backup])
}
