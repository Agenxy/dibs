// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"path/filepath"
)

func (p systemServicePlan) instructions() string {
	file := p.label() + ".plist"
	target := filepath.Join("/Library/LaunchDaemons", file)
	stop := "Stop (also prevents KeepAlive restart)"
	if p.backup {
		stop = "Stop schedule (prevents future starts)"
	}
	protection := ""
	if p.requireIncidentFloor && !p.backup {
		protection = `
PROTECTED STARTUP PREREQUISITE (not checked):
  Before Load, the board must be already protected, or a NEW EMPTY directory
  eligible for protected initialization. This flag DOES NOT convert an existing
  ordinary board. Keep the service account's persistent private HOME outside it.
  For an existing board, first complete the trusted stopped-source receipt and
  offline conversion procedure in docs/HUB-MOVE.md using matching converter builds:
    dibd -dir <stopped-source> -incident-cut
    dibd -dir <stopped-destination> -convert-incident-floor <independent-source-cut.json>
  A move to another computer needs the conversion's reviewed -relocate option;
  the service itself never gets -relocate. Verify completed conversion with
  dibd -check -require-incident-floor -dir <stopped-destination> BEFORE bootstrap.
  Do not start a copied ordinary board to manufacture its own source receipt.
  New empty boards initialize only on their first protected daemon start.
`
	}
	return protection + fmt.Sprintf(`
PRINT ONLY. Nothing was checked on this computer. Nothing was changed.
Save stdout as %s in your review directory, then review the XML and prerequisites.

ADMIN CHECKLIST (not verified):
  Account %s and group %s exist, are dedicated to this board, and are neither
  root nor members of admin/wheel or any sudo policy. Do not use an admin account.
  Program %s and EVERY ancestor are root-controlled and not writable by that
  account, including through ACLs or symlinks. Use verified matching dibs/dibd builds.
  Home %s and existing board %s belong to that account and are private (0700).
  Board secrets, backup keys/config and logs are private regular files (0600),
  owned by that account, with no extra ACL access. Prepare log files in %s
  (%s.stdout.log and %s.stderr.log). The log parent must be root-controlled,
  traversable by that account, not writable by it, and contain no symlinks.
  No other service supervises this board. Check that both the target plist and
  loaded label are absent BEFORE install. For an existing service use the update
  procedure in docs/HUB-MOVE.md instead. These commands do not enforce the checklist.
  Backups use the SAME account/home/board as the server, with configured targets.
  A system service is not a logged-in app: joined-computer wake acceptance is
  separate. Volume unlock, networking and backup target availability need testing.

ADMIN COMMANDS ONLY, not executed by Dibs:
  Review/validate: /usr/bin/plutil -lint %s
  Verify target absent (exit 0 required): /bin/test ! -e %s
  Verify no dangling target symlink (exit 0 required): /bin/test ! -L %s
  Inspect before install: /bin/launchctl print system/%s
    Continue ONLY on explicit "Could not find service" for this exact label.
    Any other error or unreadable state is NOT proof of absence.
  Install reviewed file: sudo /usr/bin/install -o root -g wheel -m 0644 %s %s
  Load: sudo /bin/launchctl bootstrap system %s
  Inspect: /bin/launchctl print system/%s
  %s: sudo /bin/launchctl bootout system/%s
  Verify absent after stop: /bin/launchctl print system/%s
    Continue ONLY on explicit "Could not find service" for this exact label.
    Any other error or unreadable state is NOT proof of absence.
  Remove, ONLY after successful stop and verification that the job is absent:
    sudo /bin/rm %s
Removing the job keeps the board, keys, logs, binaries and backup archives.
Never install a second supervisor or signal a KeepAlive daemon instead of bootout.
For updates: candidate -check BEFORE stop, verified stopped copy, then admin swap.
Rollback restores the WHOLE stopped board including serving-build.json. Read
docs/HUB-MOVE.md before any update; this renderer is not a privileged updater.
`, shellArg(file), p.user, p.group, shellArg(p.program), shellArg(p.home), shellArg(p.dir),
		shellArg(p.logs), p.logPrefix(), p.logPrefix(), shellArg(file), shellArg(target), shellArg(target), p.label(),
		shellArg(file), shellArg(target), shellArg(target), p.label(), stop, p.label(), p.label(), shellArg(target))
}
