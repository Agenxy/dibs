// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

// Explicitly opt in only on an ephemeral GitHub Linux runner. The ordinary
// package gate must never install a service on a developer's computer.
func TestLinuxSystemServiceNativeSandbox(t *testing.T) {
	if os.Getenv("DIBS_Q_SYSTEM_SERVICE") != "1" {
		t.Skip("disposable hosted Linux system-manager proof only")
	}
	if os.Geteuid() != 0 || os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Fatal("fixture refuses outside an explicitly opted-in root hosted runner")
	}
	init, err := os.ReadFile("/proc/1/comm")
	if err != nil || strings.TrimSpace(string(init)) != "systemd" {
		t.Fatal("native systemd PID 1 required", err)
	}
	f := newNativeSystemFixture(t)
	for _, layout := range []string{"under-home", "outside-home"} {
		t.Run(layout, func(t *testing.T) {
			if layout == "outside-home" {
				f.moveHome(t)
			}
			f.installDaemonPlan(t)
			f.control(t, "start", systemServiceLabel+".service")
			pid := f.waitServing(t, 0)
			f.assertNativeCommandGuards(t, pid)
			f.assertProcessProtection(t, pid)
			f.proveSandboxWrites(t)
			f.proveSSHBackup(t)
			process, err := os.FindProcess(pid)
			if err != nil || process.Kill() != nil {
				t.Fatal("could not crash fixture daemon", err)
			}
			f.waitServing(t, pid)
			f.control(t, "stop", systemServiceLabel+".service")
			job := f.job(t)
			if job["MainPID"] != "0" || job["ActiveState"] != "inactive" {
				t.Fatal("clean stop did not release the system daemon", job)
			}
			f.assertMissingFloorRefuses(t)
		})
	}
}

func (f *nativeSystemFixture) assertNativeCommandGuards(t *testing.T, pid int) {
	t.Helper()
	for _, args := range [][]string{
		{"configure", "--service"},
		{"backup", "schedule", "--install"},
		{"upgrade", "--dry-run"},
		{"stop"},
	} {
		out, err := f.asAccount(t, args...)
		if err == nil || !bytes.Contains(out, []byte("dedicated Linux system service")) {
			t.Fatalf("real CLI did not refuse system-managed board before mutation: %q: %v %s", args, err, out)
		}
		job := f.job(t)
		if job["MainPID"] != strconv.Itoa(pid) || job["ActiveState"] != "active" {
			t.Fatal("refused CLI changed the running system daemon", args, job)
		}
	}
	out, _ := f.asAccount(t, "doctor", "--json")
	var report struct{ Checks []struct{ What string } }
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatal("real doctor did not return structured system diagnostics", err, string(out))
	}
	for _, check := range report.Checks {
		if strings.Contains(check.What, "dedicated Linux system unit") {
			return // recognition only; warnings/other acceptance are NOT promoted to a doctor pass
		}
	}
	t.Fatal("real doctor failed to recognize the exact system-managed board", string(out))
}

type nativeSystemFixture struct {
	plan                 systemServicePlan
	root, programs, home string
	cli, daemon          string
	uid, gid             int
}

func newNativeSystemFixture(t *testing.T) *nativeSystemFixture {
	t.Helper()
	for _, label := range []string{systemServiceLabel + ".service", systemBackupLabel + ".service", systemBackupLabel + ".timer"} {
		path := filepath.Join("/etc/systemd/system", label)
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("fixture refuses pre-existing system unit path", path, err)
		}
	}
	for _, label := range []string{systemServiceLabel, systemBackupLabel} {
		body, err := systemdSystemJob(label, 3*time.Second)
		job, parseErr := parseSystemdProperties(body)
		if err != nil || parseErr != nil || job["LoadState"] != "not-found" || job["MainPID"] != "0" {
			t.Fatal("fixture refuses existing/unknown loaded job", label, job, err, parseErr)
		}
	}
	f := &nativeSystemFixture{}
	f.root = nativeFixtureDirectory(t, "/var/lib", "dibs-system-q-")
	f.programs = nativeFixtureDirectory(t, "/opt", "dibs-system-q-")
	f.home = nativeFixtureDirectory(t, "/home", "dibs-system-q-")
	name := "dibsq" + strconv.Itoa(os.Getpid())
	if _, err := user.Lookup(name); err == nil {
		t.Fatal("fixture refuses an existing account", name)
	}
	nativeFixtureCommand(t, "/usr/sbin/useradd", "--system", "--user-group", "--no-create-home",
		"--home-dir", f.home, "--shell", "/usr/sbin/nologin", name)
	t.Cleanup(func() {
		if out, err := procexec.Command(context.Background(), "/usr/sbin/userdel", name).CombinedOutput(); err != nil {
			t.Errorf("remove fixture account: %v %s", err, out)
		}
	})
	account, err := user.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	f.uid, err = strconv.Atoi(account.Uid)
	if err != nil {
		t.Fatal(err)
	}
	f.gid, err = strconv.Atoi(account.Gid)
	if err != nil {
		t.Fatal(err)
	}
	f.cli, f.daemon = filepath.Join(f.programs, "dibs"), filepath.Join(f.programs, "dibd")
	for dest, source := range map[string]string{f.cli: os.Getenv("DIBS_Q_CLI"), f.daemon: os.Getenv("DIBS_Q_DAEMON")} {
		data, err := os.ReadFile(source)
		if err != nil || len(data) == 0 {
			t.Fatal("fixture binary prerequisite missing", source, err)
		}
		if err := os.WriteFile(dest, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.plan = systemServicePlan{
		user: name, group: name, home: f.home, dir: filepath.Join(f.root, "board"),
		program: f.daemon, logs: filepath.Join(f.root, "unused-logs"), requireIncidentFloor: true,
	}
	for _, path := range []string{
		f.home, f.plan.dir, filepath.Join(f.home, ".dibs-run"),
		filepath.Join(f.home, ".dibs-run", "incident-floors"), boardbackup.UpgradeStore(f.plan.dir),
	} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, f.uid, f.gid); err != nil {
			t.Fatal(err)
		}
	}
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	config := filepath.Join(f.plan.dir, "dibs.toml")
	if err := os.WriteFile(config, fmt.Appendf(nil, "addr = %q\n", port.Addr), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(config, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	port.Release(t)
	return f
}

func nativeFixtureDirectory(t *testing.T, parent, prefix string) string {
	t.Helper()
	dir, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove exact fixture directory %s: %v", dir, err)
		}
	})
	return dir
}

func nativeFixtureCommand(t *testing.T, program string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	out, err := procexec.Command(ctx, program, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture command %s %q: %v %s", program, args, err, out)
	}
	return out
}

func (f *nativeSystemFixture) control(t *testing.T, verb, label string) {
	t.Helper()
	nativeFixtureCommand(t, "/usr/bin/systemctl", "--system", verb, label)
}

func (f *nativeSystemFixture) installDaemonPlan(t *testing.T) {
	t.Helper()
	args := []string{
		"configure", "--system-service", "--user", f.plan.user, "--group", f.plan.group,
		"--home", f.plan.home, "--dir", f.plan.dir, "--program", f.daemon, "--log-dir", f.plan.logs,
		"--require-incident-floor",
	}
	cmd := procexec.Command(t.Context(), f.cli, args...)
	cmd.Env = diagnosticFixtureEnv(filepath.Join(f.root, "caller-home"), filepath.Join(f.root, "unrelated"), "127.0.0.1:1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatal("production CLI failed to print native plan", err, stderr.String())
	}
	path := filepath.Join("/etc/systemd/system", systemServiceLabel+".service")
	if err := os.WriteFile(path, stdout.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			log, _ := procexec.Command(context.Background(), "/usr/bin/journalctl", "--system",
				"--unit="+systemServiceLabel+".service", "--no-pager", "--lines=80").CombinedOutput()
			t.Logf("disposable system-unit journal: %s", log)
		}
		out, err := procexec.Command(context.Background(), "/usr/bin/systemctl", "--system", "stop", systemServiceLabel+".service").CombinedOutput()
		if err != nil {
			t.Errorf("fixture service cleanup stop: %v %s", err, out)
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
		_, _ = procexec.Command(context.Background(), "/usr/bin/systemctl", "--system", "daemon-reload").CombinedOutput()
	})
	nativeFixtureCommand(t, "/usr/bin/systemd-analyze", "verify", path)
	nativeFixtureCommand(t, "/usr/bin/systemctl", "--system", "daemon-reload")
}

func (f *nativeSystemFixture) job(t *testing.T) map[string]string {
	t.Helper()
	body, err := systemdSystemJob(systemServiceLabel, 3*time.Second)
	job, parseErr := parseSystemdProperties(body)
	if err != nil || parseErr != nil {
		t.Fatal("fixture system state unreadable", err, parseErr, string(body))
	}
	return job
}

func (f *nativeSystemFixture) waitServing(t *testing.T, oldPID int) int {
	t.Helper()
	var pid int
	nativeEventually(t, func() bool {
		job := f.job(t)
		pid, _ = strconv.Atoi(job["MainPID"])
		if pid == 0 || pid == oldPID || job["ActiveState"] != "active" {
			return false
		}
		out, err := f.asAccount(t, "board", "--json")
		return err == nil && json.Valid(out)
	})
	return pid
}

func (f *nativeSystemFixture) asAccount(t *testing.T, args ...string) ([]byte, error) {
	t.Helper()
	argv := []string{
		"-u", f.plan.user, "--", "/usr/bin/env", "-i", "HOME=" + f.plan.home,
		"DIBS_DIR=" + f.plan.dir, "DIBS_TRANSPORT=local", "PATH=/usr/bin:/bin", f.cli,
	}
	return procexec.Command(t.Context(), "/usr/sbin/runuser", append(argv, args...)...).CombinedOutput()
}

func nativeEventually(t *testing.T, check func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if check() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("native system-service condition did not settle", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (f *nativeSystemFixture) assertProcessProtection(t *testing.T, pid int) {
	t.Helper()
	status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NoNewPrivs:\t1", "CapEff:\t0000000000000000", "CapBnd:\t0000000000000000"} {
		if !bytes.Contains(status, []byte(want)) {
			t.Fatal("running daemon protection not enforced", want, string(status))
		}
	}
	job := f.job(t)
	checkLinuxSystemProperties(job, func(string) {}, func(problem, hint string) { t.Fatal(problem, hint) })
	if who, err := systemProcessIdentity(pid); err != nil || who.uid != strconv.Itoa(f.uid) {
		t.Fatal("daemon did not run as dedicated account", who, err)
	}
}

func (f *nativeSystemFixture) assertMissingFloorRefuses(t *testing.T) {
	t.Helper()
	floor := filepath.Join(f.plan.home, ".dibs-run", "incident-floors")
	hidden := filepath.Join(f.plan.home, ".dibs-run", "saved-floor")
	if err := os.Rename(floor, hidden); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Rename(hidden, floor); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	})
	_, _ = procexec.Command(t.Context(), "/usr/bin/systemctl", "--system", "start", systemServiceLabel+".service").CombinedOutput()
	nativeEventually(t, func() bool { return f.job(t)["ActiveState"] == "failed" })
	if _, err := os.Lstat(floor); !os.IsNotExist(err) {
		t.Fatal("missing/hidden incident floor was recreated by protected service", err)
	}
	// Failed units are retained by systemd. Reset while it is still failed,
	// not immediately after install: an inactive fresh unit can be garbage
	// collected between show and reset-failed, so that sequence races itself.
	f.control(t, "reset-failed", systemServiceLabel+".service")
	f.control(t, "stop", systemServiceLabel+".service")
	if err := os.Rename(hidden, floor); err != nil {
		t.Fatal(err)
	}
}

func (f *nativeSystemFixture) moveHome(t *testing.T) {
	t.Helper()
	target := filepath.Join(f.root, "service-home")
	if err := os.Rename(f.plan.home, target); err != nil {
		t.Fatal("move exact fixture HOME with its outside authority", err)
	}
	f.plan.home = target
	nativeFixtureCommand(t, "/usr/sbin/usermod", "--home", target, f.plan.user)
}
