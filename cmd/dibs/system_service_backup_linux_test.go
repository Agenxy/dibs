// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/machineid"
)

func TestLinuxBackupRealCLIReadOnlyInputsAndTimer(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if account.Uid == "0" {
		t.Skip("ordinary-user planner proof; dedicated-account system-manager proof runs separately")
	}
	group, err := user.LookupGroupId(account.Gid)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	binary := filepath.Join(root, "dibs")
	buildCLIFixture(t, binary, ".")
	board := filepath.Join(root, "board")
	if err := os.Mkdir(board, 0o700); err != nil {
		t.Fatal(err)
	}
	config := prepareLinuxBackupConfig(t, board, root)
	args := []string{
		"backup", "schedule", "--system-service", "--user", account.Username, "--group", group.Name,
		"--home", filepath.Join(root, "uncreated-home"), "--dir", board, "--program", "/opt/dibs/dibs",
		"--log-dir", filepath.Join(root, "logs"), "--hour", "4", "--minute", "12",
	}
	stdout, stderr, err := runLinuxSystemPlan(t, binary, filepath.Join(root, "caller"), args)
	if err != nil {
		t.Fatalf("configured backup plan: %v %s", err, stderr)
	}
	for _, want := range []string{
		"Type=oneshot", `"backup" "run" "--scheduled"`,
		"ReadWritePaths=" + systemdPath(board), "BindReadOnlyPaths=" + systemdPath(config.SSHKey),
		"BindReadOnlyPaths=" + systemdPath(config.KnownHosts), `BindReadOnlyPaths="/usr/bin/ssh"`,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("backup unit omitted %q: %s", want, stdout)
		}
	}
	for _, path := range []string{
		filepath.Join(root, "uncreated-home", ".dibs-run"),
		filepath.Join(root, "uncreated-home", ".dibs-run", "incident-floors"), boardbackup.UpgradeStore(board),
	} {
		if !strings.Contains(stdout, "BindReadOnlyPaths="+systemdPath(path)) ||
			strings.Contains(stdout, "ReadWritePaths="+systemdPath(path)) {
			t.Error("backup must not have writable incident authority/upgrade copies", path, stdout)
		}
	}
	if strings.Contains(stdout, "DIBS_SERVICE_LOG") || strings.Contains(stdout, "Restart=") || strings.Contains(stdout, "-require-incident-floor") {
		t.Error("backup has daemon flag, file logging or a restart loop")
	}
	for _, want := range []string{"--- TIMER BEGIN ---", "OnCalendar=*-*-* 04:12:00", "Persistent=yes", "WantedBy=timers.target", "backup-status.json", "verification stage"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("backup procedure omitted %q", want)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "uncreated-home")); !os.IsNotExist(err) {
		t.Fatal("backup planner created service HOME", err)
	}
	if err := os.Chmod(config.KnownHosts, 0o644); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runLinuxSystemPlan(t, binary, filepath.Join(root, "caller"), args)
	if err == nil || stdout != "" || !strings.Contains(stderr, "0600") {
		t.Fatal("unsafe known_hosts was not refused before printing a unit", stdout, stderr, err)
	}
}

func prepareLinuxBackupConfig(t *testing.T, board, auth string) boardbackup.TransferConfig {
	t.Helper()
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := boardbackup.InitSigningKey(board)
	if err != nil {
		t.Fatal(err)
	}
	key, pins := filepath.Join(auth, "transport-key"), filepath.Join(auth, "known-hosts")
	for _, path := range []string{key, pins} {
		if err := os.WriteFile(path, []byte("fixture file; rendering does not parse SSH keys\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config := boardbackup.TransferConfig{Enrollment: boardbackup.Enrollment{
		Version: 1, Hub: machineid.Fingerprint(), Storage: strings.Repeat("b", 32), Custody: strings.Repeat("c", 32),
		Recipient: identity.Recipient().String(), Signer: signer,
	}, Host: "fixture@127.0.0.1", Port: 22, SSHKey: key, KnownHosts: pins}
	if err := boardbackup.Configure(board, config); err != nil {
		t.Fatal("configure isolated backup fixture", err)
	}
	return config
}
