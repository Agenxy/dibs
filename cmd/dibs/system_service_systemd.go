// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

var (
	systemdSystemUnits = "/etc/systemd/system"
	readSystemdJob     = systemdSystemJob
)

func systemdSystemJob(label string, limit time.Duration) ([]byte, error) {
	if label != systemServiceLabel && label != systemBackupLabel {
		return nil, errors.New("unsupported Dibs system unit; inspect the exact system label")
	}
	// A container with a non-systemd PID 1 cannot have a unit loaded into its
	// system manager. An installed file is still checked/refused separately.
	init, err := os.ReadFile("/proc/1/comm")
	if err == nil && strings.TrimSpace(string(init)) != "systemd" {
		return []byte("LoadState=not-found\nFragmentPath=\nDropInPaths=\n" +
			"NeedDaemonReload=no\nMainPID=0\nActiveState=inactive\n"), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := procexec.Command(ctx, "/usr/bin/systemctl", "--system", "show", label+".service", "--no-pager",
		"--property=LoadState,FragmentPath,DropInPaths,NeedDaemonReload,MainPID,ActiveState,SubState,User,Group,"+
			"Environment,NoNewPrivileges,ProtectSystem,ProtectHome,PrivateTmp,CapabilityBoundingSet,AmbientCapabilities")
	cmd.WaitDelay = time.Second
	var stdout, stderr appServiceDiagnosticOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		job, parseErr := parseSystemdProperties(stdout.Bytes())
		if parseErr == nil && systemdJobAbsent(job) {
			return stdout.Bytes(), nil // explicit properties, not an arbitrary failed command
		}
		return nil, fmt.Errorf("read system unit: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func systemdJobAbsent(job map[string]string) bool {
	return job["LoadState"] == "not-found" && job["MainPID"] == "0" &&
		job["FragmentPath"] == "" && job["DropInPaths"] == ""
}

func linuxSystemJobForBoard(dir string, backup bool, limit time.Duration) (*systemServicePlan, error) {
	label := systemServiceLabel
	if backup {
		label = systemBackupLabel
	}
	file := filepath.Join(systemdSystemUnits, label+".service")
	p, err := readSystemdServiceFile(file, backup)
	if errors.Is(err, os.ErrNotExist) {
		body, probeErr := readSystemdJob(label, limit)
		if probeErr != nil {
			return nil, &systemProbeUncertain{label: label, limit: limit, cause: probeErr}
		}
		job, parseErr := parseSystemdProperties(body)
		if parseErr != nil {
			return nil, parseErr
		}
		if systemdJobAbsent(job) {
			return nil, nil
		}
		return nil, fmt.Errorf("system unit %s exists without its reviewed file; "+
			"administrator: inspect its loaded fragment/drop-ins before any per-user service change", label)
	}
	if err != nil {
		return nil, fmt.Errorf("system unit not checked: %w; "+
			"administrator: review the exact file; do not install a user unit", err)
	}
	if paths.Canonical(p.dir) == paths.Canonical(dir) {
		return &p, nil // even a stopped configured system unit excludes a user supervisor
	}
	if _, err := checkedSystemdJob(p, limit); err != nil {
		return nil, err // a stale/ambiguous different-board file cannot clear this board
	}
	return nil, nil
}

func readSystemdServiceFile(path string, backup bool) (systemServicePlan, error) {
	var p systemServicePlan
	body, err := readSystemdUnitBytes(path)
	if err != nil {
		return p, err
	}
	return systemdPlanFromBytes(body, backup)
}

func readSystemdUnitBytes(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, errors.New("system unit must be a regular non-symlink file no larger than 1 MiB")
	}
	body, err := os.ReadFile(path) // #nosec G304 -- fixed-label local unit; no-follow metadata and bounded size above.
	if err != nil {
		return nil, err
	}
	if len(body) > 1<<20 {
		return nil, errors.New("system unit grew beyond 1 MiB while reading; inspect it without changing supervision")
	}
	return body, nil
}

func systemdPlanFromBytes(body []byte, backup bool) (systemServicePlan, error) {
	var p systemServicePlan
	line, _, _ := bytes.Cut(body, []byte("\n"))
	if !bytes.HasPrefix(line, []byte(systemdPlanPrefix)) {
		return p, errors.New("system unit has no supported Dibs plan receipt; administrator review required")
	}
	var m systemdPlanMetadata
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(line, []byte(systemdPlanPrefix))))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&m); err != nil {
		return p, fmt.Errorf("system unit plan receipt: %w", err)
	}
	p = systemServicePlan{
		user: m.User, group: m.Group, home: m.Home, dir: m.Board, program: m.Program,
		logs: m.Logs, sshKey: m.SSHKey, knownHosts: m.KnownHosts, backup: m.Backup,
		requireIncidentFloor: m.Protected, hour: m.Hour, minute: m.Minute,
	}
	if err := p.validate(); err != nil {
		return p, err
	}
	if err := p.validateLinuxLayout(); err != nil {
		return p, err
	}
	if p.backup != backup || p.backup && p.requireIncidentFloor || string(body) != p.systemUnit() {
		return p, errors.New("system unit differs from its complete reviewed plan; administrator must inspect local edits")
	}
	return p, nil
}

func parseSystemdProperties(body []byte) (map[string]string, error) {
	if len(body) > 1<<20 {
		return nil, errors.New("systemd properties exceed 1 MiB; loaded state not checked")
	}
	values := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		key, value, found := strings.Cut(line, "=")
		if !found || key == "" {
			return nil, errors.New("unrecognized systemd properties; loaded state not checked")
		}
		if _, duplicate := values[key]; duplicate {
			return nil, fmt.Errorf("duplicate systemd property %s; loaded state not checked", key)
		}
		values[key] = value
	}
	required := []string{"LoadState", "FragmentPath", "DropInPaths", "NeedDaemonReload", "MainPID", "ActiveState"}
	for _, key := range required {
		if _, found := values[key]; !found {
			return nil, fmt.Errorf("missing systemd property %s; loaded state not checked", key)
		}
	}
	return values, nil
}

func checkedSystemdJob(p systemServicePlan, limit time.Duration) (map[string]string, error) {
	body, err := readSystemdJob(p.label(), limit)
	if err != nil {
		return nil, fmt.Errorf("system unit loaded state not checked: %w", err)
	}
	job, err := parseSystemdProperties(body)
	if err != nil {
		return nil, err
	}
	file := filepath.Join(systemdSystemUnits, p.label()+".service")
	if job["LoadState"] != "loaded" || job["FragmentPath"] != file ||
		job["DropInPaths"] != "" || job["NeedDaemonReload"] != "no" {
		return nil, errors.New("system unit fragment/drop-ins/load state differs from the reviewed file; " +
			"administrator must inspect, not replace a user unit")
	}
	pid, err := strconv.Atoi(job["MainPID"])
	if err != nil || pid < 0 {
		return nil, errors.New("system unit MainPID is not checked")
	}
	if pid > 0 && !p.backup {
		args, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
		if err != nil || string(args) != strings.Join(p.arguments(), "\x00")+"\x00" {
			return nil, errors.New("running system daemon argv does not match the reviewed file or cannot be read")
		}
	}
	return job, nil
}
