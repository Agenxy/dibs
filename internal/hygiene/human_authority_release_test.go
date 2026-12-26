//go:build darwin || linux

// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"context"
	"debug/elf"
	"debug/gosym"
	"debug/macho"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

// Stripped binaries still need their runtime function table for stack traces.
// Inspect that, not optional debug symbols. Each binary must expose main.main:
// failing to read its table must never turn a missing fixture into a pass.
// Native linked-image proof is on the two supported daemon OSes, not Windows.
func TestHumanAuthorityFixtureNotLinkedIntoReleaseBinaries(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := procexec.Command(ctx, "go", "build", "-p", "1", "-trimpath", "-ldflags=-s -w -buildid=", "-o", dir+string(filepath.Separator),
		"./cmd/dibd", "./cmd/dibs")
	cmd.Dir = repoRoot(t)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0") // same static/stripped profile as production; not a stamp/install proof
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build stripped release images: %v\n%s", err, output)
	}
	for _, name := range []string{"dibd", "dibs"} {
		t.Run(name, func(t *testing.T) {
			functions, err := humanAuthorityLinkedFunctions(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			var positive bool
			for _, name := range functions {
				positive = positive || name == "main.main"
				if strings.Contains(name, "NewWithHumanAuthorityForTest") || strings.Contains(name, "/internal/humanauthoritytest.") {
					t.Errorf("test-only human-authority symbol linked in release image: %s", name)
				}
			}
			if !positive {
				t.Fatalf("no main.main among %d functions: symbol absence would be vacuous", len(functions))
			}
			t.Logf("read %d runtime functions including main.main from stripped %s", len(functions), name)
		})
	}
}

func humanAuthorityLinkedFunctions(path string) ([]string, error) {
	var data []byte
	var text uint64
	if runtime.GOOS == "darwin" {
		image, err := macho.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = image.Close() }()
		pcln, code := image.Section("__gopclntab"), image.Section("__text")
		if pcln == nil || code == nil {
			return nil, fmt.Errorf("%s: missing runtime function or text section", path)
		}
		data, err = pcln.Data()
		if err != nil {
			return nil, err
		}
		text = code.Addr
	} else {
		image, err := elf.Open(path)
		if err != nil {
			return nil, err
		}
		defer func() { _ = image.Close() }()
		pcln, code := image.Section(".gopclntab"), image.Section(".text")
		if pcln == nil || code == nil {
			return nil, fmt.Errorf("%s: missing runtime function or text section", path)
		}
		data, err = pcln.Data()
		if err != nil {
			return nil, err
		}
		text = code.Addr
	}
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text))
	if err != nil {
		return nil, err
	}
	functions := make([]string, 0, len(table.Funcs))
	for _, fn := range table.Funcs {
		functions = append(functions, fn.Name)
	}
	return functions, nil
}
