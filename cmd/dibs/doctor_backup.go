// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
)

const overdueBackup = 36 * time.Hour

func (d *diagnosis) checkUpgradeInventory(dir string) {
	if err := boardbackup.CheckLocalUpgradeInventory(dir); err != nil {
		d.bad("pre-upgrade board copy is blocked: "+err.Error(),
			"move every unclassified entry aside before stopping the daemon or replacing binaries; do not delete board state")
	}
}

func (d *diagnosis) checkBackup(dir string, now time.Time) {
	inventory, err := boardbackup.InspectInventory(dir)
	if err == nil && inventory.Operator != 0 {
		d.note(fmt.Sprintf("backup inventory excludes %d local operator files", inventory.Operator))
	}
	if err == nil && inventory.Unknown != 0 {
		d.warn(fmt.Sprintf("Dibs backup excludes %d unclassified entries; examples %q", inventory.Unknown, inventory.Sample),
			"review these names before relying on a backup. Dibs leaves unclassified entries out.")
	}
	if err := boardbackup.CheckCustodyAbsent(dir); err != nil {
		d.bad(err.Error(), "keep the recovery key on the separate recovery computer")
	}
	if _, err := os.Lstat(filepath.Join(dir, boardbackup.ConfigFile)); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(backupJobPath(dir)); err == nil {
			d.bad("daily backup job exists without a recovery enrollment or signing key",
				"enroll this hub with dibs backup signing-key and dibs backup configure")
		}
		return
	}
	if _, err := boardbackup.ReadConfig(dir); err != nil {
		d.bad("daily backup configuration is invalid: "+err.Error(),
			"check the enrolled computers and SSH pin, then run dibs backup configure")
		return
	}
	status, err := boardbackup.LoadStatus(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		d.bad("daily backup status could not be read: "+err.Error(), "inspect backup-status.json and run dibs backup run")
		return
	}
	if status.Error != "" {
		d.bad("last daily backup failed: "+strings.Join(strings.Fields(status.Error), " "),
			"check the hub and archive receiver, then retry with dibs backup run")
	}
	switch {
	case status.LastGood.IsZero():
		d.warn("no verified daily backup recorded", "run dibs backup run and check dibs backup list")
	case now.Sub(status.LastGood) > overdueBackup:
		d.warn("last verified daily backup is older than 36 hours ("+status.LastGood.Format(time.RFC3339)+")",
			"check the "+dailyBackupJobDescription(dir)+" and retry with dibs backup run")
	case status.Error == "":
		d.ok("last verified daily backup: " + status.LastGood.Format(time.RFC3339))
	}
}

func dailyBackupJobDescription(dir string) string {
	if p, err := systemServiceOrBackupForBoard(dir); err != nil || p != nil {
		return "system daily backup job as the dedicated service account"
	}
	return "daily user job"
}
