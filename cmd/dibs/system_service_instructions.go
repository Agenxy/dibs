// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardbackup"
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
  For an existing board, follow the offline procedure in docs/HUB-MOVE.md using
  matching converter builds. Take the receipt on the trusted original computer:
    dibd -dir <stopped-source> -incident-cut
  Use that cut and the intended server's backup signer to enroll offline custody.
  As the service account, install the signed enrollment on the stopped
  destination BEFORE converting it:
    dibd -dir <stopped-destination> -enroll-incident-custody <enrollment.json> -custodian-pin <verified-public-pin>
    dibd -dir <stopped-destination> -convert-incident-floor <independent-source-cut.json>
  A move to another computer needs the conversion's reviewed -relocate option;
  the service itself never gets -relocate. Verify completed conversion with
  dibd -check -require-incident-floor -dir <stopped-destination> BEFORE bootstrap.
  Do not start a copied ordinary board to manufacture its own source receipt.
  New empty boards initialize on their first protected daemon start. Stop the
  job after initialization and before accepting real data. As the service account,
  obtain its generation-zero stopped cut:
    dibd -dir <new-protected-board> -incident-enrollment-cut
  Use that cut to enroll offline custody and install the signed enrollment on
  the stopped board. Restart protected and verify a backup before relying on it.
`
	}
	return protection + p.upgradeStoreInstructions() + p.startupInstructions() + fmt.Sprintf(`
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
  (%s.stdout.log and %s.stderr.log). Log parent: owner root, group %s, mode 0750,
  with no extra ACL access or symlinks. Mode 0710 does not satisfy doctor.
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
  Hash reviewed and installed files: /usr/bin/shasum -a 256 %s %s
    Both SHA-256 digests MUST match; this command's exit 0 alone only means it read both files.
  Verify exact installed bytes (exit 0 required): /usr/bin/cmp -s %s %s
  Inspect disabled overrides BEFORE Load: /bin/launchctl print-disabled system
    If this exact label is disabled, do not keep retrying bootstrap. An administrator
    must review the disabled override; the renderer does not enable a job.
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
		shellArg(p.logs), p.logPrefix(), p.logPrefix(), p.group,
		shellArg(file), shellArg(target), shellArg(target), p.label(),
		shellArg(file), shellArg(target), shellArg(file), shellArg(target), shellArg(file), shellArg(target),
		shellArg(target), p.label(), stop, p.label(), p.label(), shellArg(target))
}

func (p systemServicePlan) upgradeStoreInstructions() string {
	if p.backup {
		return ""
	}
	store := boardbackup.UpgradeStore(p.dir)
	parent := shellArg(filepath.Dir(store))
	account, group := shellArg(p.user), shellArg(p.group)
	serviceTest := "sudo -u " + account + " -g " + group + " /bin/test"
	return fmt.Sprintf(`
PRE-UPGRADE COPY DIRECTORY (not checked):
  Prepare this private sibling before bootstrap, including for a new board:
    %[1]s
  On its first start, a new protected board records its initial incident floor
  before startup checks whether to save a verified pre-upgrade copy.
  If the job is already retrying startup, boot it out before correcting the
  directory.

  Before install, verify that user %[3]s and group %[4]s resolve to the
  reviewed service UID and GID. Verify that the parent %[2]s and every
  ancestor are real directories with the reviewed ownership and modes and
  no extra ACL grants. The service account must be able to read and traverse
  the parent and must have no write access. For example, the parent can be
  root-owned with the service group at 0750. These checks must exit zero:
    %[5]s -r %[2]s
    %[5]s -x %[2]s
    %[5]s '!' -w %[2]s

  Inspect the exact sibling without following symlinks:
    /bin/ls -ldne %[1]s
  Run install only if the exact entry is missing. If it exists, skip install
  and proceed to the same verification below. A dangling symlink counts as
  an existing entry. Resolve any other inspection error before continuing.
    sudo /usr/bin/install -d -o %[3]s -g %[4]s -m 0700 %[1]s

  Verify the sibling, whether new or existing:
    /bin/ls -ldne %[1]s
  Require a real directory with the reviewed service UID and GID, mode 0700,
  and no extra ACL grants. These service-user checks must also exit zero:
    %[5]s -d %[1]s
    %[5]s -x %[1]s
    %[5]s -w %[1]s
  Correct every failed check before bootstrap.
`, shellArg(store), parent, account, group, serviceTest)
}

func (p systemServicePlan) startupInstructions() string {
	if p.backup {
		return ""
	}
	cli := filepath.Join(filepath.Dir(p.program), "dibs")
	log := filepath.Join(p.dir, "dibd.log")
	return fmt.Sprintf(`
SERVER STARTUP DIAGNOSTICS (print only, not checked):
  Before bootstrap, know the normal startup/refusal log: %s
  After profile preparation, macOS service stdout/stderr and crash output are
  redirected there; server.stdout.log and server.stderr.log may remain empty.
  Failures before redirection may still use those launchd files. An unusable
  normal log may cause a private fallback log under the same board directory.
  Normal dibd.log rotates after 20 MiB, retaining three older files. Size is
  checked before startup appends and after managed log writes. This is not a hard byte cap:
  raw writes and bursts can overshoot until the next check. Rotation failures
  warn without stopping the server. The bounded API tail is not a disk-log cap.
  Fallback and launchd logs are not rotated by this policy. KeepAlive can still
  add refusal output; stop the job before inspection and correct the refusal.
  Verify the matching CLI is installed beside dibd before using this command:
    %s
  Service-account doctor (explicit HOME and board, not root):
    sudo -u %s /usr/bin/env HOME=%s DIBS_DIR=%s %s doctor --json
  If the server is not confirmed running by launchctl print, stop the exact
  KeepAlive job BEFORE reading its refusal log; do not retry bootstrap in a loop:
    sudo /bin/launchctl bootout system/%s
  Verify absent after bootout: /bin/launchctl print system/%s
    Require explicit "Could not find service" for this label. Any other error
    is not proof of absence; resolve it as administrator before retrying.
  Read startup log AFTER bootout:
    sudo -u %s /usr/bin/tail -n 100 %s
  Correct the refusal before another reviewed bootstrap. These are instructions,
  not commands executed by this renderer.
`, shellArg(log), shellArg(cli), shellArg(p.user), shellArg(p.home), shellArg(p.dir), shellArg(cli),
		p.label(), p.label(), shellArg(p.user), shellArg(log))
}
