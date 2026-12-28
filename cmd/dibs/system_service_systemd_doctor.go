// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/agenxy/dibs/internal/boardbackup"
)

func checkLinuxSystemService(dir string, ok reportFn, warn, bad fixFn) bool {
	p, err := systemServiceOrBackupWithin(dir, systemDiagnosticProbeLimit)
	if err != nil {
		if isSystemProbeUncertain(err) {
			warn("system service not checked; continuing normal diagnostics", err.Error())
			return false
		}
		bad("system service not checked", err.Error())
		return true
	}
	if p == nil {
		return false
	}
	ok("board has a dedicated Linux system unit: " + p.label() + ".service")
	checkDuplicateSystemService(*p, warn, bad)
	checkLinuxSystemFile(*p, ok, bad)
	if p.backup {
		bad("system backup exists without its matching daemon",
			"administrator: reconcile both reviewed system plans; do not install a user replacement")
		return true
	}
	job, err := checkedSystemdJob(*p, systemDiagnosticProbeLimit)
	if err != nil {
		warn("loaded system unit not checked", err.Error())
	} else {
		checkLinuxSystemProperties(job, ok, bad)
		if job["ActiveState"] != "active" || job["MainPID"] == "0" {
			bad("system daemon is not confirmed running", "administrator: inspect journalctl --system --unit="+
				p.label()+".service; do not start a user unit")
		}
	}
	checkLinuxSystemAccount(*p, job, ok, warn, bad)
	checkLinuxBackupPlan(*p, ok, warn, bad)
	warn("boot, runtime sandbox and remote wake acceptance are not checked by doctor",
		"qualify isolated boot without login, crash restart, shutdown, both HOME layouts and a real SSH backup; "+
			"unit properties alone are not enforcement proof")
	return true
}

func checkLinuxSystemFile(p systemServicePlan, ok reportFn, bad fixFn) {
	path := filepath.Join(systemdSystemUnits, p.label()+".service")
	checkLinuxUnitFile(path, ok, bad)
}

func checkLinuxUnitFile(path string, ok reportFn, bad fixFn) {
	info, err := os.Lstat(path)
	if err != nil {
		bad("system unit owner not checked", err.Error())
		return
	}
	uid, _, known := systemFileIDs(info)
	if !known || uid != 0 || info.Mode().Perm()&0o022 != 0 || !info.Mode().IsRegular() {
		bad("system unit is not a protected root-owned regular file",
			"administrator: inspect exact ownership, mode, symlinks and ACLs before starting it")
		return
	}
	if err := systemNoAliasParents(path); err != nil {
		bad("system unit ancestor not checked", err.Error())
	} else if err := systemACLCheck(path); err != nil {
		bad("system unit ACL not checked", err.Error())
	} else {
		ok("system unit is root-owned, without observed write access or extra ACLs")
	}
}

func checkLinuxSystemProperties(job map[string]string, ok reportFn, bad fixFn) {
	want := map[string]string{
		"NoNewPrivileges": "yes", "ProtectSystem": "strict", "ProtectHome": "tmpfs",
		"PrivateTmp": "yes", "CapabilityBoundingSet": "", "AmbientCapabilities": "",
	}
	for key, value := range want {
		actual, present := job[key]
		if !present || actual != value {
			bad("loaded system sandbox property differs or is unknown: "+key,
				"administrator: compare the effective unit and journal with the reviewed plan; "+
					"do not weaken a setting to start")
			return
		}
	}
	ok("loaded system sandbox properties match the plan (not runtime enforcement proof)")
}

func checkLinuxSystemAccount(p systemServicePlan, job map[string]string, ok reportFn, warn, bad fixFn) {
	account, err := user.Lookup(p.user)
	if err != nil {
		warn("system account not checked", err.Error())
		return
	}
	groups, err := account.GroupIds()
	if err != nil {
		warn("system supplementary groups not checked", err.Error())
		return
	}
	who := systemServiceIdentity{uid: account.Uid, gid: account.Gid, groups: groups}
	if account.Uid == "0" || slices.Contains(groups, "0") || linuxPrivilegedGroup(groups) {
		bad("service account has observed root/admin group membership",
			"use a dedicated non-admin account, not this identity")
		return
	}
	group, err := user.LookupGroup(p.group)
	if err != nil || group.Gid != account.Gid {
		bad("configured service group is not the account's primary group",
			"administrator: inspect the dedicated account and unit")
		return
	}
	if job != nil {
		pid, _ := strconv.Atoi(job["MainPID"])
		if pid > 0 {
			actual, err := systemProcessIdentity(pid)
			if err != nil || actual.uid != who.uid || actual.gid != who.gid {
				bad("running system process UID/GID differs or is unreadable",
					"administrator: inspect the actual MainPID; do not infer identity from the unit file")
			}
		}
	}
	if err := systemProgramProtection(p.program, who); err != nil {
		bad("system program or ancestor is not protected/not checked", err.Error())
	}
	private := []string{
		p.home, p.dir, filepath.Join(p.home, ".dibs-run"),
		filepath.Join(p.home, ".dibs-run", "incident-floors"), boardbackup.UpgradeStore(p.dir),
	}
	for _, path := range private {
		reportSystemPrivate(path, who, true, ok, warn, bad)
	}
	warn("login/password lock and sudo policy not checked",
		"administrator: verify a nologin shell, locked password, no sudo/polkit privileges and no other workload; "+
			"group observations alone do not prove this")
}

func linuxPrivilegedGroup(groups []string) bool {
	for _, name := range []string{"sudo", "wheel", "admin"} {
		group, err := user.LookupGroup(name)
		if err == nil && slices.Contains(groups, group.Gid) {
			return true
		}
	}
	return false
}

func checkLinuxBackupPlan(server systemServicePlan, ok reportFn, warn, bad fixFn) {
	p, err := linuxSystemJobForBoard(server.dir, true, systemDiagnosticProbeLimit)
	if err != nil || p == nil {
		warn("system backup plan not checked",
			fmt.Sprintf("%v; review backup schedule --system-service, never a user timer", err))
		return
	}
	if p.user != server.user || p.group != server.group || p.home != server.home {
		bad("backup and daemon service identities differ",
			"review the same dedicated account, group, HOME and board in both units")
	}
	checkLinuxSystemFile(*p, ok, bad)
	if _, err := checkedSystemdJob(*p, systemDiagnosticProbeLimit); err != nil {
		warn("backup effective service not checked", err.Error())
	}
	path := filepath.Join(systemdSystemUnits, p.label()+".timer")
	checkLinuxUnitFile(path, ok, bad)
	body, err := readSystemdUnitBytes(path)
	if err != nil || string(body) != p.systemTimer() {
		bad("backup timer missing, unreadable or different from the reviewed plan",
			"administrator: inspect the exact timer file, loaded calendar and drop-ins; never create a second schedule")
	}
	warn("backup timer activation and real transfer not checked",
		"administrator: inspect systemctl --system list-timers and qualify a scheduled receipt and a refused wrong host key")
}
