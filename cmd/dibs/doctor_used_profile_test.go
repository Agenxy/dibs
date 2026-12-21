// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/localtransport"
)

func usedDoctorProfile(t *testing.T) string {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("Unix file permission contract")
	}
	home := t.TempDir()
	dir := filepath.Join(home, ".dibs")
	for _, path := range []string{home, dir} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return dir
}

func usedDoctorFile(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("synthetic fixture only"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func usedDoctorReport(t *testing.T) (doctorReport, string, error) {
	t.Helper()
	// The old audit can print more than a pipe buffer. Capture to a private
	// file so measuring that noisy failure cannot deadlock the probe itself.
	f, err := os.CreateTemp(t.TempDir(), "doctor-output-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	before := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = before }()
	doctorErr := doctor([]string{"--json", "--ipc-preflight"})
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	out := string(body)
	var report doctorReport
	if jerr := json.Unmarshal([]byte(out), &report); jerr != nil {
		t.Fatal("doctor did not return one JSON report", jerr)
	}
	return report, out, doctorErr
}

func TestDoctorUsedProfileKeepsOneCredentialProblemVisible(t *testing.T) {
	dir := usedDoctorProfile(t)
	for _, name := range []string{"rollback", "rollback-previous", ".rollback-12345"} {
		folder := filepath.Join(dir, name)
		if err := os.Mkdir(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range 32 {
			usedDoctorFile(t, filepath.Join(folder, fmt.Sprintf("old-program-%03d", i)), 0o755)
		}
	}
	usedDoctorFile(t, filepath.Join(dir, ".nonces-12345"), 0o600)
	usedDoctorFile(t, filepath.Join(dir, "org.agenxy.dibs.plist.backup"), 0o644)
	credential := filepath.Join(dir, "harness-session-nonces-v1.json")
	usedDoctorFile(t, credential, 0o644)
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || report.Problems != 1 {
		t.Fatalf("used profile must have exactly the real credential problem: problems=%d healthy=%v err=%v",
			report.Problems, report.Healthy, err)
	}
	if !strings.Contains(out, credential) || report.Warnings == 0 {
		t.Fatal("credential or operator-file warning disappeared")
	}
	info, statErr := os.Stat(credential)
	if statErr != nil || info.Mode().Perm() != 0o644 {
		t.Fatal("read-only diagnosis changed credential mode")
	}
}

func TestDoctorProgramCopiesDoNotExhaustPrivateStateBudget(t *testing.T) {
	dir := usedDoctorProfile(t)
	folder := filepath.Join(dir, "rollback")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range privateAuditLimit + 32 {
		usedDoctorFile(t, filepath.Join(folder, fmt.Sprintf("old-program-%04d", i)), 0o755)
	}
	report, out, err := usedDoctorReport(t)
	if err != nil || !report.Healthy || report.Problems != 0 || strings.Contains(out, "INCOMPLETE") {
		t.Fatalf("retained programs consumed state budget or became private-file problems: problems=%d healthy=%v err=%v",
			report.Problems, report.Healthy, err)
	}
}

func TestDoctorPrivateFindingsAreGroupedAndBounded(t *testing.T) {
	for _, tc := range []struct {
		count   int
		samples int
		suffix  string
	}{{7, 7, ""}, {32, 8, "(+24 more)"}} {
		t.Run(fmt.Sprint(tc.count), func(t *testing.T) {
			dir := usedDoctorProfile(t)
			folder := filepath.Join(dir, "session-cache")
			if err := os.Mkdir(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			for i := range tc.count {
				usedDoctorFile(t, filepath.Join(folder, fmt.Sprintf("token-%03d", i)), 0o644)
			}
			report, out, err := usedDoctorReport(t)
			objects := fmt.Sprintf("(%d objects)", tc.count)
			if err == nil || report.Problems != 1 || !strings.Contains(out, objects) ||
				strings.Count(out, "token-") != tc.samples {
				t.Fatalf("same folder/cause must produce one problem showing %d names; problems=%d output=%q err=%v",
					tc.samples, report.Problems, out, err)
			}
			if tc.suffix == "" && strings.Contains(out, " more)") ||
				tc.suffix != "" && !strings.Contains(out, tc.suffix) {
				t.Fatalf("unexpected remaining-object count in %q", out)
			}
		})
	}
}

func TestDoctorBackupOmissionsDoNotWaivePrivateDataRules(t *testing.T) {
	for _, name := range []string{
		"host.credential", "service.credential", "host-human.key", ".nonces-12345",
		"dibd-manual.log", "dibs.toml.bak-previous", "saved-backup.age", "backup.log",
	} {
		t.Run(name, func(t *testing.T) {
			dir := usedDoctorProfile(t)
			usedDoctorFile(t, filepath.Join(dir, name), 0o644)
			report, out, err := usedDoctorReport(t)
			if err == nil || report.Healthy || !strings.Contains(out, name) {
				t.Fatal("backup omission or operator label waived a private-data check", name)
			}
		})
	}
}

func TestDoctorProgramExceptionCannotHideLinkedOrExternalBackup(t *testing.T) {
	dir := usedDoctorProfile(t)
	outside := filepath.Join(t.TempDir(), "rollback-saved-backup")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	usedDoctorFile(t, filepath.Join(outside, "credential"), 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, "rollback-linked")); err != nil {
		t.Fatal(err)
	}
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, "unsafe retained-program boundary") {
		t.Fatal("linked program directory accepted")
	}
	out, err = captureStdout(t, func() error {
		return doctor([]string{"--json", "--ipc-preflight", "--private-path", outside})
	})
	if err == nil || !strings.Contains(out, filepath.Join(outside, "credential")) {
		t.Fatal("explicit external backup inherited the program-copy exception")
	}
}

func TestDoctorProgramCopiesRequireAPrivateContainingProfile(t *testing.T) {
	dir := usedDoctorProfile(t)
	folder := filepath.Join(dir, "rollback")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	usedDoctorFile(t, filepath.Join(folder, "old-program"), 0o755)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, "unsafe retained-program boundary") {
		t.Fatal("retained program exception accepted a reachable containing profile")
	}
}

func TestDoctorCertificateModesAreReportedBeforeRepairAndCleanAfter(t *testing.T) {
	dir := usedDoctorProfile(t)
	names := []string{"tls-ca.pem", "tls-join-cert.pem"}
	for _, name := range names {
		usedDoctorFile(t, filepath.Join(dir, name), 0o644)
	}
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Problems != 1 {
		t.Fatal("same-folder exposed certificate modes not grouped", report.Problems)
	}
	for _, name := range names {
		if !strings.Contains(out, name) {
			t.Fatal("certificate not reported before serving mode repair", name)
		}
		if err := os.Chmod(filepath.Join(dir, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	report, _, err = usedDoctorReport(t)
	if err != nil || !report.Healthy || report.Problems != 0 {
		t.Fatal("private certificate modes still diagnosed", report.Problems, err)
	}
}

func TestDoctorBackupLogsRequireOneLinkEvenAtPrivateMode(t *testing.T) {
	for _, name := range []string{"backup.log", "backup.fallback-12345.log"} {
		t.Run(name, func(t *testing.T) {
			dir := usedDoctorProfile(t)
			outside := filepath.Join(t.TempDir(), "retained-log")
			usedDoctorFile(t, outside, 0o600)
			if err := os.Link(outside, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
			report, out, err := usedDoctorReport(t)
			if err == nil || report.Healthy || !strings.Contains(out, "one link") {
				t.Fatal("scheduled backup log bypassed one-link privacy rule")
			}
		})
	}
}

func TestDoctorIPCPreflightAuditsFilesBeforeAPlannedRootTightening(t *testing.T) {
	dir := usedDoctorProfile(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	usedDoctorFile(t, filepath.Join(dir, "private-session-copy"), 0o644)
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Problems != 1 || !strings.Contains(out, "will be tightened from 0755") ||
		!strings.Contains(out, "non-private file mode") || !strings.Contains(out, "private-session-copy") {
		t.Fatalf("planned cutover must keep auditing the profile's files: %v %s", err, out)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("preflight changed the pending root: %v", err)
	}
}

func TestDoctorUsedProfileConfigMode(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    os.FileMode
		warning bool
	}{
		{"readable", 0o644, true},
		{"group writable", 0o664, false},
		{"other writable", 0o646, false},
		{"write ACL", 0o644, false},
		{"hard link", 0o600, false},
		{"symlink", 0o600, false},
		{"readable directory", 0o644, false},
		{"nested config", 0o644, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := usedDoctorProfile(t)
			path := filepath.Join(dir, "dibs.toml")
			switch tc.name {
			case "nested config":
				nested := filepath.Join(dir, "nested")
				if err := os.Mkdir(nested, 0o700); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(nested, "dibs.toml")
			case "readable directory":
				if err := os.Chmod(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			target := path
			if tc.name == "hard link" || tc.name == "symlink" {
				target = filepath.Join(filepath.Dir(dir), "config")
			}
			usedDoctorFile(t, target, tc.mode)
			if err := os.WriteFile(target, []byte("# owner-edited settings\n"), tc.mode); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "hard link":
				if err := os.Link(target, path); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "write ACL":
				if runtimeGOOS() != "darwin" {
					t.Skip("requires macOS ACLs")
				}
				if out, err := exec.Command("/bin/chmod", "+a", "everyone allow write", path).CombinedOutput(); err != nil {
					t.Fatalf("setup: config ACL: %v %s", err, out)
				}
			}
			report, out, err := usedDoctorReport(t)
			if tc.warning {
				if err != nil || !report.Healthy || report.Warnings == 0 ||
					!strings.Contains(out, "chmod 600 "+shellArg(path)) {
					t.Fatalf("readable config should warn with a repair command: %v\n%s", err, out)
				}
				info, err := os.Lstat(path)
				if err != nil || info.Mode().Perm() != tc.mode {
					t.Fatal("doctor changed the config mode")
				}
			} else if err == nil || report.Healthy || !strings.Contains(out, path) {
				t.Fatalf("unsafe config was missed: %v\n%s", err, out)
			}
		})
	}
}
