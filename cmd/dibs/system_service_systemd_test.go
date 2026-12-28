// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func linuxPlanFixture(t *testing.T) systemServicePlan {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Linux absolute path contract")
	}
	return systemServicePlan{
		user: "board_svc", group: "board_svc", home: "/home/board_svc",
		dir: "/srv/dibs/board %n $HOME", program: "/opt/dibs/dibd", logs: "/var/log/dibs",
	}
}

func TestLinuxSystemUnitPreservesLiteralPathExpansion(t *testing.T) {
	p := linuxPlanFixture(t)
	p.home += " %h $HOME"
	unit := p.systemUnit()
	for _, want := range []string{
		`Environment="HOME=/home/board_svc %%h $HOME"`,
		`BindPaths="/home/board_svc %%h $HOME/.dibs-run"`,
		`ExecStart="/opt/dibs/dibd" "-dir" "/srv/dibs/board %%n $$HOME"`,
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("path expansion changed: want %s in\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "DIBS_SERVICE_LOG") {
		t.Fatal("Linux must use journal output, not service file logs")
	}
}

func TestLinuxSystemUnitReceiptChecksWholeBody(t *testing.T) {
	p := linuxPlanFixture(t)
	file := filepath.Join(t.TempDir(), "unit.service")
	for name, body := range map[string]string{
		"unchanged":        p.systemUnit(),
		"extra setting":    p.systemUnit() + "\n[Service]\nReadWritePaths=/\n",
		"weakened sandbox": strings.Replace(p.systemUnit(), "ProtectSystem=strict", "ProtectSystem=no", 1),
		"wrong account":    strings.Replace(p.systemUnit(), "User=board_svc", "User=root", 1),
		"unknown receipt":  strings.Replace(p.systemUnit(), systemdPlanPrefix, "# unknown: ", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := readSystemdServiceFile(file, false)
			if name == "unchanged" {
				if err != nil || got.dir != p.dir {
					t.Fatal("canonical plan not recognized", got, err)
				}
			} else if err == nil {
				t.Fatal("edited/unknown plan accepted")
			}
		})
	}
}

func TestLinuxSystemProbeRequiresPositiveAbsence(t *testing.T) {
	_ = linuxPlanFixture(t)
	oldDir, oldProbe := systemdSystemUnits, readSystemdJob
	systemdSystemUnits = t.TempDir()
	t.Cleanup(func() { systemdSystemUnits, readSystemdJob = oldDir, oldProbe })
	for name, body := range map[string]string{
		"absent":          linuxAbsentProperties(),
		"loaded no file":  strings.Replace(linuxAbsentProperties(), "LoadState=not-found", "LoadState=loaded", 1),
		"missing pid":     strings.Replace(linuxAbsentProperties(), "MainPID=0\n", "", 1),
		"duplicate field": linuxAbsentProperties() + "LoadState=not-found\n",
		"malformed":       "garbage",
	} {
		t.Run(name, func(t *testing.T) {
			readSystemdJob = func(string, time.Duration) ([]byte, error) { return []byte(body), nil }
			p, err := linuxSystemJobForBoard("/srv/selected", false, time.Second)
			if name == "absent" {
				if p != nil || err != nil {
					t.Fatal("positive absence refused", p, err)
				}
			} else if err == nil {
				t.Fatal("unknown/loaded system job treated as absent")
			}
		})
	}
	readSystemdJob = func(string, time.Duration) ([]byte, error) { return nil, errors.New("fixture unavailable") }
	if _, err := linuxSystemJobForBoard("/srv/selected", false, time.Second); !isSystemProbeUncertain(err) {
		t.Fatal("missing file plus unavailable probe must stay UNKNOWN", err)
	}
}

func TestLinuxOtherBoardReceiptDoesNotHideStaleLoadedUnit(t *testing.T) {
	p := linuxPlanFixture(t)
	oldDir, oldProbe := systemdSystemUnits, readSystemdJob
	systemdSystemUnits = t.TempDir()
	t.Cleanup(func() { systemdSystemUnits, readSystemdJob = oldDir, oldProbe })
	file := filepath.Join(systemdSystemUnits, p.label()+".service")
	if err := os.WriteFile(file, []byte(p.systemUnit()), 0o600); err != nil {
		t.Fatal(err)
	}
	readSystemdJob = func(string, time.Duration) ([]byte, error) {
		t.Fatal("selected file must refuse without a probe")
		return nil, nil
	}
	if got, err := linuxSystemJobForBoard(p.dir, false, time.Second); got == nil || err != nil {
		t.Fatal("selected system plan was not recognized", got, err)
	}
	for _, suffix := range []string{"NeedDaemonReload=yes\n", "DropInPaths=/etc/override.conf\n", "FragmentPath=/unrelated\n"} {
		body := "LoadState=loaded\nMainPID=0\nActiveState=inactive\nFragmentPath=" + file + "\nDropInPaths=\nNeedDaemonReload=no\n"
		key, _, _ := strings.Cut(suffix, "=")
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, key+"=") {
				lines[i] = strings.TrimSpace(suffix)
			}
		}
		readSystemdJob = func(string, time.Duration) ([]byte, error) { return []byte(strings.Join(lines, "\n")), nil }
		if _, err := linuxSystemJobForBoard("/srv/selected", false, time.Second); err == nil {
			t.Fatal("stale/different loaded unit cleared another board", suffix)
		}
	}
}

func linuxAbsentProperties() string {
	return "LoadState=not-found\nFragmentPath=\nDropInPaths=\nNeedDaemonReload=no\nMainPID=0\nActiveState=inactive\n"
}

func TestMacSystemUnitRendererStaysFrozenOnEveryHost(t *testing.T) {
	p := linuxPlanFixture(t)
	for _, protected := range []bool{false, true} {
		p.requireIncidentFloor = protected
		if got, want := p.plist(), protectedSystemXML(frozenOrdinarySystemXML(p), protected); got != want {
			t.Fatal("macOS plist bytes changed beyond the canonical protected flag", got)
		}
	}
}
