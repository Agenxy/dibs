// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

// The pre-replacement door must keep the last admitted writer's real software,
// not merely accept a new flag or report success without retaining anything.
func TestInstallcheckCommandRetainsLastAdmittedWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("private local upgrade copies are unsupported")
	}
	ctx, cancel := testexec.BuildContext(t, time.Minute)
	defer cancel()
	root := t.TempDir()
	installed, dir := filepath.Join(root, "installed"), filepath.Join(root, "board")
	for _, folder := range []string{installed, dir} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := boardbackup.RecordServingBuild(dir, "0.0.16"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		cmd := procexec.Command(ctx, "go", "build", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16",
			"-o", filepath.Join(installed, name), "../../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build previous %s: %v\n%s", name, err, out)
		}
	}
	bin := filepath.Join(root, "installcheck")
	build := procexec.Command(ctx, "go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build installcheck: %v\n%s", err, out)
	}
	cmd := procexec.Command(ctx, bin, "-retain-from", installed)
	cmd.Env = append(os.Environ(), "HOME="+root, "DIBS_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("retention may not block installation: %v\n%s", err, out)
	}
	cache := boardbackup.UpgradePayloadCache(dir)
	for _, name := range []string{"dibs", "dibd"} {
		got, err := os.ReadFile(filepath.Join(cache, name))
		if err != nil {
			t.Fatalf("successful pre-install command did not retain previous %s: %v\n%s", name, err, out)
		}
		want, err := os.ReadFile(filepath.Join(installed, name))
		if err != nil || string(got) != string(want) {
			t.Fatalf("retained %s is not the installed previous image: %v", name, err)
		}
	}
}
