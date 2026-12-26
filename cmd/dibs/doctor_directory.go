// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/ui"
)

func (d *diagnosis) checkIPCDirectory(dir string) bool {
	if !localtransport.Supported() {
		if d.ipcPreflight {
			d.bad("local IPC preflight is unavailable on this platform", localtransport.UnsupportedHint)
			return false
		}
		return true
	}
	status, err := localtransport.InspectDirectory(dir)
	if errors.Is(err, os.ErrNotExist) {
		if d.ipcPreflight {
			d.bad("local data directory does not exist yet", "select the existing board before assessing an upgrade")
			return false
		}
		d.warn("local data directory does not exist yet", "start dibd to create its private directory before IPC cutover")
		return !d.ipcPreflight
	}
	if err != nil {
		what := "local IPC directory preflight refuses this profile"
		if status.Mode != "" {
			what += fmt.Sprintf(" (mode %s, uid %d, gid %d)", status.Mode, status.UID, status.GID)
		}
		d.bad(what, err.Error())
		return false
	}
	if !d.checkConfiguredTLSKey(dir) {
		return false
	}
	metadata := fmt.Sprintf("mode %s, uid %d, gid %d", status.Mode, status.UID, status.GID)
	if status.WillTighten {
		d.warn("local IPC directory will be tightened from "+status.Mode+" to 0700 ("+metadata+")",
			"the upgraded daemon can tighten this owned directory through its handle; other OS users cannot write it. "+
				"preflight has changed nothing. Complete the expected-client transport inventory before restarting")
		return !d.ipcPreflight
	}
	d.ok("local IPC directory is private (" + metadata + ")")
	notice, err := localtransport.ConsumeTightening(dir)
	if err != nil {
		d.warn("directory-tightening history is unknown", err.Error())
	} else if notice != nil {
		d.warn("local IPC directory tightened from "+notice.FromMode+" at "+notice.At.Format(time.RFC3339),
			"startup completed the safe permission change; this clean check acknowledges the derived notice")
	}
	return true
}

func (d *diagnosis) checkInheritedDirectory(inherited string) {
	// Doctor exists to explain a directory the current version would not have
	// created. Give one ordered command: moving the directory before stopping
	// its service, or repointing the service before moving it, leaves it broken.
	if inherited == "" {
		return
	}
	fix := "nothing is wrong and nothing is required. To adopt the current name, " +
		"`dibs upgrade --adopt-dir`, which stops the daemon, moves the directory, " +
		"repoints the service and starts it again in that order"
	if unit := unitPinning(inherited); unit != "" {
		fix += " (" + unit + " pins the old path, so a bare `mv` would leave the " +
			"service starting against a directory that is gone)"
	}
	d.warn("data directory is "+inherited+", named by an older version", fix)
}

func (d *diagnosis) checkConfiguredTLSKey(dir string) bool {
	cfg, err := boardconfig.Load(dir)
	if err != nil {
		d.bad("cannot preflight the selected TLS key configuration", err.Error())
		return false
	}
	if cfg.TLSKey != "" {
		if err := localtransport.PrivateFile(cfg.TLSKey, false); err != nil {
			d.bad("configured TLS private key is unsafe or unavailable", err.Error())
			return false
		}
	}
	return true
}

func (d *diagnosis) run(verbose bool) error {
	selected, err := paths.SelectDir(false)
	if err != nil {
		d.bad("cannot select the service's board directory", err.Error())
		return err
	}
	dir, inherited := selected.Dir, selected.Inherited
	d.dataDir = dir
	if !d.ipcPreflight {
		if handled, err := d.runSystemLocal(dir); handled {
			return err
		}
	}
	d.checkUpgradeInventory(dir)
	d.note("data directory source: " + selected.Source)
	d.serviceDirectoryNote(selected)
	d.auditPrivateData(dir)
	d.auditLogUnits(dir)
	if !d.ipcPreflight {
		d.checkJoinListenerConfig(dir)
	}
	if !d.checkIPCDirectory(dir) || d.ipcPreflight {
		return earlyDoctorResult(d.probs, d.warns)
	}
	checkOrphanedAppService(d.note, d.warn)

	// Through the shared vocabulary rather than raw escape codes. The inline
	// version wrote colour unconditionally, so `dibs doctor > report.txt`,
	// which is exactly what somebody does before opening an issue: produced a
	// file full of escape sequences, and NO_COLOR did nothing at all.

	d.prose(ui.Bold("dibs doctor") + ui.Dim(": data dir "+ui.Path(dir)) + "\n")

	d.checkInheritedDirectory(inherited)
	d.checkRecoveryCache()

	joined, err := joinedHostProfile(dir)
	if err != nil {
		d.bad("cannot read the joined-host profile", err.Error())
		return earlyDoctorResult(d.probs, d.warns)
	}
	if joined {
		d.checkHostAuthority(dir)
		return d.checkJoinedHostCredential(dir)
	}
	if isJoinedBoard(dir) {
		d.warn("this joining profile holds the hub's shared local.secret",
			"run dibs mcp-config --board to enroll this host and import its own credential")
	}

	return d.runUserLocal(dir, verbose)
}

func (d *diagnosis) checkJoinListenerConfig(dir string) {
	cfg, err := boardconfig.Load(dir)
	var joinErr *boardconfig.JoinAddrError
	if errors.As(err, &joinErr) {
		d.warn("unsafe joined-host listener configuration", joinErr.Error())
	}
	if err == nil && cfg.Join.Addr != "" {
		d.note("configured joined-host HTTPS listener at " + cfg.Join.Addr)
	}
}
