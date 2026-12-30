// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorPrivateAuditConfigKeepsAutomaticExternalKeyCoverage(t *testing.T) {
	dir := usedDoctorProfile(t)
	key := filepath.Join(t.TempDir(), "external-key")
	usedDoctorFile(t, key, 0o644)
	// Intentionally not a valid TLS pair: an audit must inspect metadata, not
	// load these private bytes to validate a certificate or key.
	config := fmt.Sprintf("tls_key = %q\ntls_cert = %q\n", key, filepath.Join(t.TempDir(), "missing-cert"))
	if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	report, out, err := usedDoctorReport(t)
	if err == nil || report.Healthy || !strings.Contains(out, key) ||
		!strings.Contains(out, "non-private file mode") || strings.Contains(out, "synthetic fixture only") {
		t.Fatalf("automatic external-key metadata coverage lost or private contents disclosed: %v %s", err, out)
	}
}

func TestDoctorPrivateAuditRefusesUnsafeConfigAndContinues(t *testing.T) {
	for _, kind := range []string{"link", "large", "unreadable", "malformed", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := usedDoctorProfile(t)
			config := filepath.Join(dir, "dibs.toml")
			marker := "PRIVATE_CONFIG_VALUE_MUST_NOT_BE_PRINTED"
			switch kind {
			case "link":
				target := filepath.Join(t.TempDir(), "configuration")
				usedDoctorFile(t, target, 0o600)
				if err := os.Symlink(target, config); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(config, 0o700); err != nil {
					t.Fatal(err)
				}
			case "large":
				usedDoctorFile(t, config, 0o600)
				if err := os.Truncate(config, privateAuditConfigLimit+1); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				if os.Geteuid() == 0 {
					t.Skip("root can read mode-000 files")
				}
				usedDoctorFile(t, config, 0)
			case "malformed":
				if err := os.WriteFile(config, []byte("tls_key = "+marker), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bad := filepath.Join(dir, "other-credential")
			usedDoctorFile(t, bad, 0o644)
			d := &diagnosis{dataDir: dir}
			d.auditPrivateData(dir)
			out := privateAuditText(d)
			if !strings.Contains(out, "private Dibs audit configuration unavailable") ||
				!strings.Contains(out, "external TLS key NOT checked") || !strings.Contains(out, "INCOMPLETE") ||
				!strings.Contains(out, bad) || strings.Contains(out, marker) {
				t.Fatalf("unsafe config read/concealed or audit failed to continue: %s", out)
			}
		})
	}
}

func TestDoctorPrivateAuditConfigReplacementIsNotRead(t *testing.T) {
	dir := usedDoctorProfile(t)
	path := filepath.Join(dir, "dibs.toml")
	usedDoctorFile(t, path, 0o600)
	expected, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "not-configuration")
	usedDoctorFile(t, target, 0o600)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if f, err := openPrivateAuditConfig(path, expected); err == nil {
		_ = f.Close()
		t.Fatal("configuration swapped to a link was opened")
	}
}
