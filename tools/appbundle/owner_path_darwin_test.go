// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestNativeOwnerComparesBothCanonicalPaths(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "Dibs.app")
	other := filepath.Join(root, "Other.app")
	if err := os.MkdirAll(app, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(app)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("../../internal/notify/app/service_owner.inc")
	if err != nil {
		t.Fatal(err)
	}
	// Compile the shipping guard, without constructing SMAppService. Go's
	// realpath spelling and Foundation's /private prefix elision must agree.
	script := "import Foundation\nimport ServiceManagement\n" + string(body) + `
let selected = CommandLine.arguments[1]
let other = URL(fileURLWithPath: CommandLine.arguments[2])
guard nativeServiceOwnerPath(selected, matches: URL(fileURLWithPath: selected)) else { fatalError("canonical owner refused") }
guard !nativeServiceOwnerPath(selected, matches: other) else { fatalError("other copy admitted") }
guard !nativeServiceOwnerPath("Dibs.app", matches: URL(fileURLWithPath: selected)) else { fatalError("relative receipt admitted") }
`
	file := filepath.Join(root, "main.swift")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/usr/bin/swift", file, canonical, other).CombinedOutput(); err != nil {
		t.Fatalf("shipping native owner path guard: %v %s", err, out)
	}
}
