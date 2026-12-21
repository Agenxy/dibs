// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/agenxy/dibs/internal/procexec"
)

type packageInfo struct{ ImportPath, Dir string }

func goOutput(ctx context.Context, tool, dir string, args ...string) ([]byte, error) {
	command := procexec.Command(ctx, tool, args...)
	command.Dir = dir
	body, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", args[0], err, body)
	}
	return body, nil
}

func lookupPackage(ctx context.Context, tool, dir, pattern string) (packageInfo, error) {
	body, err := goOutput(ctx, tool, dir, "list", "-json", pattern)
	if err != nil {
		return packageInfo{}, err
	}
	var info packageInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return packageInfo{}, fmt.Errorf("cannot identify %s from go list: %w", pattern, err)
	}
	if info.ImportPath == "" || info.Dir == "" {
		return packageInfo{}, fmt.Errorf("incomplete package identity from go list for %s", pattern)
	}
	return info, nil
}

func prepareSuite(ctx context.Context, tool, dir, pattern, root, stamp string) (suite, error) {
	info, err := lookupPackage(ctx, tool, dir, pattern)
	if err != nil {
		return suite{}, err
	}
	binary := filepath.Join(root, "suite.test")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	args := []string{"test", "-race", "-c", "-o", binary}
	if stamp != "" {
		args = append(args, "-ldflags=-X github.com/agenxy/dibs/internal/build.Version="+stamp)
	}
	args = append(args, pattern)
	if _, err := goOutput(ctx, tool, dir, args...); err != nil {
		return suite{}, err
	}
	converter, err := goOutput(ctx, tool, dir, "tool", "-n", "test2json")
	if err != nil {
		return suite{}, err
	}
	target := suite{
		Binary: binary, Dir: info.Dir, Package: info.ImportPath,
		Converter: strings.TrimSpace(string(converter)),
	}
	target.Names, err = listTests(ctx, target, root)
	return target, err
}

func listTests(parent context.Context, target suite, root string) ([]string, error) {
	ctx, cancel := context.WithTimeout(parent, shardDeadline)
	defer cancel()
	tmp := filepath.Join(root, "inventory")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return nil, err
	}
	command := procexec.Command(ctx, target.Binary, "-test.list=.")
	command.Dir = target.Dir
	command.Env = append(os.Environ(), "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp, "DIBS_NOTIFY=off")
	body, err := command.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("list compiled tests: %w: %s", err, body)
	}
	var names []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Benchmark") {
			continue // ordinary go test does not enable benchmarks
		}
		if strings.ContainsAny(line, " /\t") ||
			!strings.HasPrefix(line, "Test") && !strings.HasPrefix(line, "Example") && !strings.HasPrefix(line, "Fuzz") {
			return nil, fmt.Errorf("unexpected compiled test inventory line %q", line)
		}
		if seen[line] {
			return nil, fmt.Errorf("compiled test inventory repeats %s", line)
		}
		seen[line] = true
		names = append(names, line)
	}
	return names, nil
}

func runOtherPackages(ctx context.Context, tool, dir string, output io.Writer) error {
	cli, err := lookupPackage(ctx, tool, dir, "./cmd/dibs")
	if err != nil {
		return err
	}
	body, err := goOutput(ctx, tool, dir, "list", "./...")
	if err != nil {
		return err
	}
	packages, err := otherPackages(strings.Fields(string(body)), cli.ImportPath)
	if err != nil {
		return err
	}
	args := append([]string{"test", "-race", "-count=1", "-timeout=15m"}, packages...)
	command := procexec.Command(ctx, tool, args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "DIBS_NOTIFY=off")
	command.Stdout, command.Stderr = output, output
	return command.Run()
}

func otherPackages(packages []string, cli string) ([]string, error) {
	var result []string
	found := false
	for _, pkg := range packages {
		if pkg == cli {
			found = true
		} else {
			result = append(result, pkg)
		}
	}
	if !found || len(result) == 0 {
		return nil, fmt.Errorf("go list did not provide the CLI and its other packages; refuse a partial race gate")
	}
	return result, nil
}
