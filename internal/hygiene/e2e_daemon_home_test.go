// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The test daemon reads client installations even when -dir points to a
// temporary board. Keep daemon launches on the fixture environment, including
// restarts and preflights. The browser suite exercises the actual isolation.
func TestE2EDaemonsUseScratchHome(t *testing.T) {
	root := filepath.Join(repoRoot(t), "internal", "mcp", "e2e")
	bunCommand := regexp.MustCompile(`(?:\bcmd:\s*|\bBun\.spawn(?:Sync)?\(\s*)\[([^\]]*)\]\s*,\s*`)
	daemonCommand := regexp.MustCompile(`(?:^\s*(?:dibd|bin|relBin|devSource)\s*,|["']--?dir["']\s*,)`)
	pythonDaemon := regexp.MustCompile(`\bsubprocess\.(?:Popen|run)\(\s*\[\s*LANESD\s*,[^\]]*\]\s*,\s*`)
	var bunCount, pythonCount int
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "node_modules" {
			return filepath.SkipDir
		}
		ext := filepath.Ext(path)
		if entry.IsDir() || (ext != ".ts" && ext != ".js" && ext != ".py") {
			return nil
		}
		body, err := os.ReadFile(path) // #nosec G304 -- paths from the fixture source tree
		if err != nil {
			return err
		}
		source := string(body)
		if ext == ".py" {
			for _, launch := range pythonDaemon.FindAllStringIndex(source, -1) {
				pythonCount++
				if !strings.HasPrefix(source[launch[1]:], "env=fixture_daemon_env(") {
					t.Errorf("%s:%d daemon launch needs env=fixture_daemon_env(...)", path, strings.Count(source[:launch[0]], "\n")+1)
				}
			}
			return nil
		}
		for _, launch := range bunCommand.FindAllStringSubmatchIndex(source, -1) {
			if !daemonCommand.MatchString(source[launch[2]:launch[3]]) {
				continue
			}
			bunCount++
			if !strings.HasPrefix(source[launch[1]:], "env: fixtureDaemonEnv(") {
				t.Errorf("%s:%d daemon launch needs env: fixtureDaemonEnv(...)", path, strings.Count(source[:launch[0]], "\n")+1)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if bunCount == 0 || pythonCount == 0 {
		t.Fatalf("guard found %d Bun and %d Python daemon launches", bunCount, pythonCount)
	}
}
