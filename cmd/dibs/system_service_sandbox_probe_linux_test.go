// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
)

type nativeSandboxEvidence struct {
	UID                               int
	NoNewPrivileges, EmptyCaps        bool
	OutsideReadOnly, HomeConstrained  bool
	PrivateTemporary, CanWritePrivate bool
	FloorWritable, UpgradeWritable    bool
}

// The test image is copied root-owned and setuid in the fixture. Running it
// through the CLI-derived unit must NOT gain root. No production binary or
// account is changed; this entry is only a disposable sandbox probe process.
func TestLinuxSystemSandboxProbe(t *testing.T) {
	if os.Getenv("DIBS_Q_SYSTEM_PROBE") != "1" {
		t.Skip("child of the disposable hosted system-manager fixture")
	}
	evidence := nativeSandboxEvidence{UID: os.Geteuid()}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	evidence.NoNewPrivileges = bytes.Contains(status, []byte("NoNewPrivs:\t1"))
	evidence.EmptyCaps = bytes.Contains(status, []byte("CapEff:\t0000000000000000")) &&
		bytes.Contains(status, []byte("CapBnd:\t0000000000000000"))
	outside := os.Getenv("DIBS_Q_OUTSIDE")
	err = os.WriteFile(filepath.Join(outside, "denied"), []byte("must not escape"), 0o600)
	evidence.OutsideReadOnly = errors.Is(err, syscall.EROFS)
	// TestMain deliberately replaces HOME/DIBS_DIR for all tests. Retain the
	// actual unit paths as explicit probe inputs rather than accidentally
	// measuring the test harness's private temporary home.
	home := os.Getenv("DIBS_Q_PROBE_HOME")
	board := os.Getenv("DIBS_Q_PROBE_BOARD")
	homeMarker := filepath.Join(home, "hidden-marker")
	if os.Getenv("DIBS_Q_HOME_HIDDEN") == "1" {
		_, err := os.Lstat(homeMarker)
		evidence.HomeConstrained = os.IsNotExist(err)
	} else {
		err := os.WriteFile(homeMarker, []byte("must remain read-only"), 0o600)
		evidence.HomeConstrained = errors.Is(err, syscall.EROFS)
	}
	marker := os.Getenv("DIBS_Q_TMP_MARKER")
	_, err = os.Lstat(marker)
	evidence.PrivateTemporary = os.IsNotExist(err)
	if err := os.WriteFile(marker, []byte("private namespace"), 0o600); err != nil {
		evidence.PrivateTemporary = false
	}
	floor := filepath.Join(home, ".dibs-run", "incident-floors", "sandbox-write")
	err = os.WriteFile(floor, []byte("fixture"), 0o600)
	evidence.FloorWritable = err == nil
	if err == nil {
		_ = os.Remove(floor)
	}
	upgrade := filepath.Join(boardbackup.UpgradeStore(board), "sandbox-write")
	err = os.WriteFile(upgrade, []byte("fixture"), 0o600)
	evidence.UpgradeWritable = err == nil
	if err == nil {
		_ = os.Remove(upgrade)
	}
	output := os.Getenv("DIBS_Q_PROBE_OUTPUT")
	evidence.CanWritePrivate = true
	data, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, data, 0o600); err != nil {
		t.Fatal("private board output was not writable", err)
	}
}

func (f *nativeSystemFixture) proveSandboxWrites(t *testing.T) {
	t.Helper()
	probe := filepath.Join(f.programs, "sandbox-probe")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(probe, image, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(probe, os.ModeSetuid|0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(f.root, "writable-without-sandbox")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(outside, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	// Assert DAC allows this account to write BEFORE attributing a later EROFS
	// to ProtectSystem. Otherwise a broken setup looks like sandbox enforcement.
	canary := filepath.Join(outside, "baseline")
	nativeFixtureCommand(t, "/usr/sbin/runuser", "-u", f.plan.user, "--", "/usr/bin/touch", canary)
	if err := os.Remove(canary); err != nil {
		t.Fatal(err)
	}
	homeMarker := filepath.Join(f.plan.home, "hidden-marker")
	if err := os.WriteFile(homeMarker, []byte("real private home"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(homeMarker, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	tmpMarker := filepath.Join("/tmp", "dibs-system-q-"+strconv.Itoa(os.Getpid()))
	file, err := os.OpenFile(tmpMarker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("host namespace"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(tmpMarker) })
	f.runSandboxProbe(t, probe, outside, tmpMarker)
	if data, err := os.ReadFile(tmpMarker); err != nil || string(data) != "host namespace" {
		t.Fatal("private /tmp write changed host marker", string(data), err)
	}
}

func (f *nativeSystemFixture) runSandboxProbe(t *testing.T, probe, outside, tmpMarker string) {
	t.Helper()
	stage := filepath.Join(f.plan.dir, ".backup-stage-"+strconv.Itoa(os.Getpid()))
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(stage, f.uid, f.gid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stage) })
	output := filepath.Join(stage, "evidence.json")
	unit := f.plan.systemUnit()
	execLine := "ExecStart=" + systemdArg(probe) + ` "-test.run=^TestLinuxSystemSandboxProbe$"`
	lines := strings.Split(unit, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "ExecStart=") {
			lines[i] = execLine
		}
	}
	unit = strings.Join(lines, "\n") + "\n[Service]\n"
	hidden := "0"
	if protectedHomePath(f.plan.home) {
		hidden = "1"
	}
	for key, value := range map[string]string{
		"DIBS_Q_SYSTEM_PROBE": "1", "DIBS_Q_OUTSIDE": outside,
		"DIBS_Q_HOME_HIDDEN": hidden, "DIBS_Q_TMP_MARKER": tmpMarker, "DIBS_Q_PROBE_OUTPUT": output,
		"DIBS_Q_PROBE_HOME": f.plan.home, "DIBS_Q_PROBE_BOARD": f.plan.dir,
	} {
		unit += "Environment=" + systemdLiteral(key+"="+value) + "\n"
	}
	label := "org.agenxy.dibs.system.probe.service"
	path := filepath.Join("/etc/systemd/system", label)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(unit); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if t.Failed() {
			out, _ := procexec.Command(ctx, "/usr/bin/journalctl", "--system", "--unit="+label,
				"--no-pager", "--lines=80").CombinedOutput()
			t.Logf("sandbox probe journal: %s", out)
		}
		_, _ = procexec.Command(ctx, "/usr/bin/systemctl", "--system", "stop", label).CombinedOutput()
		_ = os.Remove(path)
		_, _ = procexec.Command(ctx, "/usr/bin/systemctl", "--system", "daemon-reload").CombinedOutput()
	})
	nativeFixtureCommand(t, "/usr/bin/systemctl", "--system", "daemon-reload")
	f.control(t, "start", label)
	var evidence nativeSandboxEvidence
	nativeEventually(t, func() bool {
		data, err := os.ReadFile(output)
		return err == nil && json.Unmarshal(data, &evidence) == nil
	})
	f.control(t, "stop", label)
	if evidence.UID != f.uid || !evidence.NoNewPrivileges || !evidence.EmptyCaps ||
		!evidence.OutsideReadOnly || !evidence.HomeConstrained || !evidence.PrivateTemporary ||
		!evidence.CanWritePrivate || !evidence.FloorWritable || !evidence.UpgradeWritable {
		t.Fatalf("full emitted sandbox not enforced against setuid probe: %+v", evidence)
	}
	if err := os.RemoveAll(stage); err != nil {
		t.Fatal("remove completed exact fixture probe stage before daemon/backup checks", err)
	}
}
