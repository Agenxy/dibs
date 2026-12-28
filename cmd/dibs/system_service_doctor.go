// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
)

var systemProcessExecutable = processExecutable

func (d *diagnosis) runSystemLocal(dir string) (bool, error) {
	if checkSystemService(dir, d.ok, d.warn, d.bad) {
		d.checkSystemBoardEvidence(dir)
		return true, earlyDoctorResult(d.probs, d.warns)
	}
	return false, nil
}

func checkSystemService(dir string, ok reportFn, warn, bad fixFn) bool {
	if runtime.GOOS == "linux" {
		return checkLinuxSystemService(dir, ok, warn, bad)
	}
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
	if p.backup {
		bad("system daily backup exists without a matching system server plan",
			"administrator: reconcile the exact reviewed system jobs; do not install a per-user replacement")
		checkSystemServiceFile(*p, ok, warn, bad)
		checkSystemBackupLoaded(*p, ok, warn, bad)
		return true
	}
	ok("board is configured for system/" + p.label() + ", not the per-user service")
	checkSystemServiceFile(*p, ok, warn, bad)
	checkSystemUpgradeStore(*p, ok, warn, bad)
	checkDuplicateSystemService(*p, warn, bad)
	body, err := readSystemServiceJob(p.label(), systemDiagnosticProbeLimit)
	if err != nil {
		if errors.Is(err, errAppServiceNotLoaded) {
			bad("system service file exists but the job is not loaded",
				"administrator: inspect the reviewed file and bootstrap system, "+
					"not configure --service; see docs/HUB-MOVE.md")
		} else {
			warn("loaded system service not checked", err.Error())
		}
		return true
	}
	job, err := parseSystemLoadedJob(body, p.label())
	if err != nil {
		warn("loaded system service not checked", err.Error())
		return true
	}
	checkLoadedSystemPlan(*p, job, ok, warn, bad)
	checkRunningSystemAccount(*p, job, ok, warn, bad)
	warn("boot and joined-computer wake acceptance not checked by doctor",
		"system-domain RunAtLoad starts after required volumes unlock; qualify restart, "+
			"real joined-computer mail/wake and daily backup on the test board before moving the fleet. "+
			"No cross-account wake route is implied")
	return true
}

func checkSystemUpgradeStore(p systemServicePlan, ok reportFn, warn, bad fixFn) {
	store := boardbackup.UpgradeStore(p.dir)
	if _, err := os.Lstat(store); errors.Is(err, os.ErrNotExist) {
		warn("system board pre-upgrade copy directory is missing: "+store,
			"if the service account cannot write the parent, startup can refuse before writing reader requirements. "+
				"Administrator: if the job is retrying, boot it out first. Create this sibling as "+p.user+
				" with mode 0700, with service-account read and search access on the parent. See docs/HUB-MOVE.md")
		return
	} else if err != nil {
		warn("system board pre-upgrade copy directory not checked: "+store, err.Error())
		return
	}
	account, err := user.Lookup(p.user)
	if err != nil {
		warn("system board pre-upgrade copy directory ownership not checked: "+store,
			"administrator: verify the exact directory belongs to the configured service account and has mode 0700")
		return
	}
	reportSystemPrivate(store, systemServiceIdentity{uid: account.Uid}, true, ok, warn, bad)
}

func checkSystemServiceFile(p systemServicePlan, ok reportFn, warn, bad fixFn) {
	file := filepath.Join(systemLaunchDaemons, p.label()+".plist")
	info, err := os.Lstat(file)
	if err != nil {
		warn("system plist protection not checked", err.Error())
		return
	}
	uid, _, known := systemFileIDs(info)
	if !known {
		warn("system plist owner not checked", "administrator: verify root ownership and no group/world writes")
	} else if uid != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 {
		bad("system plist is not root-owned and protected",
			"administrator: install the reviewed regular file as root:wheel 0644, without extra ACL grants")
	} else if err := systemACLCheck(file); err != nil {
		warn("system plist ACL not checked", err.Error())
	} else {
		ok("system plist is root-owned without group/world writes or extra ACL grants")
	}
}

func checkLoadedSystemPlan(p systemServicePlan, job systemLoadedJob, ok reportFn, warn, bad fixFn) {
	want := map[string]string{
		"path":    filepath.Join(systemLaunchDaemons, p.label()+".plist"),
		"program": p.program, "username": p.user, "stdout path": filepath.Join(p.logs, p.logPrefix()+".stdout.log"),
		"stderr path": filepath.Join(p.logs, p.logPrefix()+".stderr.log"), "umask": "77",
	}
	for key, expected := range want {
		value, found := job.fields[key]
		switch {
		case !found:
			warn("loaded system "+key+" not checked",
				"launchctl did not expose this field; administrator must compare the loaded job with the reviewed file")
		case value != expected:
			bad("loaded system "+key+" differs from file",
				"administrator: stop and reload the exact reviewed system job; do not install a per-user replacement")
		default:
			ok("loaded system " + key + " matches file")
		}
	}
	switch {
	case job.args == nil:
		warn("loaded system arguments not checked",
			"launchctl did not expose arguments; administrator: compare the exact loaded job with its file")
	case !slices.Equal(job.args, p.arguments()):
		bad("loaded system arguments differ from file",
			"administrator: compare launchctl print system/"+p.label()+" with the reviewed plist")
	default:
		ok("loaded system arguments match file")
	}
	for key, expected := range map[string]string{
		"HOME": p.home, "DIBS_DIR": p.dir,
		"DIBS_SERVICE_LOG": "1", "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
	} {
		value, found := job.env[key]
		switch {
		case !found:
			warn("loaded system "+key+" not checked", "launchctl did not expose this environment field")
		case value != expected:
			bad("loaded system "+key+" differs from file",
				"administrator: compare the loaded environment with the reviewed plist")
		}
	}
	checkLoadedSystemProperties(p, job, warn, bad)
}

func checkLoadedSystemProperties(p systemServicePlan, job systemLoadedJob, warn, bad fixFn) {
	props, found := job.fields["properties"]
	if !found {
		warn("loaded system restart properties not checked", "launchctl did not expose job properties")
		return
	}
	values := strings.Split(props, "|")
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}
	if p.backup {
		if slices.Contains(values, "keepalive") {
			bad("loaded system backup unexpectedly has KeepAlive", "administrator: reload the reviewed daily job without a loop")
		}
		return
	}
	if !slices.Contains(values, "keepalive") || !slices.Contains(values, "runatload") {
		bad("loaded system server restart properties differ from file",
			"administrator: reload the reviewed RunAtLoad/KeepAlive system job")
	}
}

func checkRunningSystemAccount(p systemServicePlan, job systemLoadedJob, ok reportFn, warn, bad fixFn) {
	pidText, knownPID := job.fields["pid"]
	state, knownState := job.fields["state"]
	if !knownPID || !knownState {
		warn("running system daemon account not checked", "launchctl did not expose the job's PID and state")
		return
	}
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 || state != "running" {
		bad("system daemon is not observed running",
			"administrator: inspect system/"+p.label()+" and its private logs; do not signal or start another supervisor")
		return
	}
	if executable, err := systemProcessExecutable(pid); err != nil {
		warn("running system process executable not checked", err.Error())
	} else if executable != p.program {
		bad("running system process executable differs from file",
			"administrator: verify the actual PID and root-owned program before trusting the job")
		return
	} else {
		ok("running system process executable path matches file; installed-byte identity requires the update receipt")
	}
	who, err := systemProcessIdentity(pid)
	if who.privileged() {
		bad("system daemon runs as root or an admin/wheel account",
			"administrator: stop it and correct the dedicated non-admin account before restarting")
		return
	}
	if err != nil {
		warn("running system daemon account not checked", err.Error())
		return
	}
	checkConfiguredSystemAccount(p, who, ok, warn, bad)
	warn("sudo policy and live supplementary process groups not checked",
		"administrator: audit the dedicated account's privileges; doctor does not invoke sudo or elevate")
	checkSystemStorage(p, who, ok, warn, bad)
}

func checkConfiguredSystemAccount(p systemServicePlan, who systemServiceIdentity, ok reportFn, warn, bad fixFn) {
	account, uerr := user.Lookup(p.user)
	group, gerr := user.LookupGroup(p.group)
	switch {
	case uerr != nil || gerr != nil:
		warn("configured account versus running uid/gid not checked",
			"account or group lookup unavailable; administrator must verify the loaded job's actual account")
	case account.Uid != who.uid || group.Gid != who.gid:
		bad("running system daemon uid/gid differs from file",
			"administrator: correct the loaded service account/group before use")
	default:
		ok("running daemon uid/gid matches the dedicated account, with no root/admin/wheel membership observed")
	}
}

func checkSystemStorage(p systemServicePlan, who systemServiceIdentity, ok reportFn, warn, bad fixFn) {
	if err := systemProgramProtection(p.program, who); err != nil {
		bad("system program or an ancestor is unprotected or not checked", err.Error())
	} else {
		ok("system program and every ancestor are root-controlled and not writable by the observed account")
	}
	for _, path := range []string{p.home, p.dir} {
		reportSystemPrivate(path, who, true, ok, warn, bad)
	}
	// Root-controlled log parent prevents launchd reopening a service-created
	// symlink. Log bytes remain private to the same service account.
	if err := systemLogProtection(p.logs, who); err != nil {
		bad("system log parent unprotected or not checked", err.Error())
	}
	files := []string{
		filepath.Join(p.logs, p.logPrefix()+".stdout.log"),
		filepath.Join(p.logs, p.logPrefix()+".stderr.log"),
		filepath.Join(p.dir, "local.secret"), filepath.Join(p.dir, "key"),
	}
	for _, file := range files {
		reportSystemPrivate(file, who, false, ok, warn, bad)
	}
	backup, err := systemJobForBoardWithin(p.dir, true, systemDiagnosticProbeLimit)
	if err != nil {
		warn("system backup job not checked", err.Error())
		return
	}
	if backup == nil {
		warn("no system daily backup plan for this board",
			"review dibs backup schedule --system-service; do not install the per-user timer")
		return
	}
	if backup.user != p.user || backup.group != p.group || backup.home != p.home {
		bad("system backup account/home differs from server", "use the same dedicated account, group and HOME in both jobs")
	}
	checkSystemServiceFile(*backup, ok, warn, bad)
	if err := systemProgramProtection(backup.program, who); err != nil {
		bad("system backup program or ancestor unprotected or not checked", err.Error())
	}
	if err := systemLogProtection(backup.logs, who); err != nil {
		bad("system backup log parent unprotected or not checked", err.Error())
	}
	for _, path := range []string{
		filepath.Join(p.dir, boardbackup.ConfigFile), filepath.Join(p.dir, "backup-signing.key"),
		filepath.Join(backup.logs, "backup.stdout.log"), filepath.Join(backup.logs, "backup.stderr.log"),
	} {
		reportSystemPrivate(path, who, false, ok, warn, bad)
	}
	if c, err := boardbackup.ReadConfig(p.dir); err != nil {
		warn("system backup key paths not checked", err.Error())
	} else {
		for _, path := range []string{c.SSHKey, c.KnownHosts} {
			reportSystemPrivate(path, who, false, ok, warn, bad)
		}
	}
	checkSystemBackupLoaded(*backup, ok, warn, bad)
}

func reportSystemPrivate(path string, who systemServiceIdentity, directory bool, ok reportFn, warn, bad fixFn) {
	err := systemPrivatePath(path, who, directory)
	switch {
	case err == nil:
		ok("private service-owned path: " + path)
	case strings.Contains(err.Error(), "not checked") || errors.Is(err, os.ErrPermission):
		warn("path privacy not checked: "+path,
			err.Error()+"; administrator: inspect as the service account, never loosen permissions for doctor")
	default:
		bad("path privacy failed: "+path, err.Error())
	}
}

func checkSystemBackupLoaded(p systemServicePlan, ok reportFn, warn, bad fixFn) {
	body, err := readSystemServiceJob(p.label(), systemDiagnosticProbeLimit)
	if err != nil {
		warn("system daily backup loaded job not checked", fmt.Sprint(err))
		return
	}
	job, err := parseSystemLoadedJob(body, p.label())
	if err != nil {
		warn("system daily backup loaded job not checked", err.Error())
		return
	}
	checkLoadedSystemPlan(p, job, ok, warn, bad)
	warn("loaded backup calendar not checked",
		"administrator: compare the daily calendar with the reviewed file and measure one scheduled run; no KeepAlive loop")
}

func checkDuplicateSystemService(p systemServicePlan, warn, bad fixFn) {
	pin, found, err := paths.PinnedService()
	if err != nil {
		warn("per-user service conflict not checked", err.Error())
		return
	}
	if found && paths.Canonical(pin.Dir) == paths.Canonical(p.dir) {
		bad("system and per-user service both name the same board",
			"administrator: identify and remove the old per-user supervisor before starting "+
				"the system service; preserve the board")
	}
}
