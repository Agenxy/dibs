// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestSystemServicePlansArePrintOnly(t *testing.T) {
	for _, backup := range []bool{false, true} {
		name := "server"
		if backup {
			name = "backup"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			board := filepath.Join(root, "board & <kept> 'quoted'")
			home := filepath.Join(root, "service-home")
			logs := filepath.Join(root, "private-logs")
			binary := "dibd"
			label := "org.agenxy.dibs.system"
			if backup {
				binary, label = "dibs", "org.agenxy.dibs.backup.system"
			}
			program := filepath.Join(root, "root-controlled", binary)
			args := []string{
				"--system-service", "--user", "board_svc", "--group", "board_svc",
				"--home", home, "--dir", board, "--program", program, "--log-dir", logs,
			}
			entry := func() error { return configure(args) }
			if backup {
				args = append(args, "--hour", "3", "--minute", "30")
				entry = func() error { return backupCmd(append([]string{"schedule"}, args...)) }
			}
			out, err := captureStdout(t, entry)
			if runtime.GOOS == "linux" {
				if backup {
					if err == nil || !strings.Contains(err.Error(), "read existing Linux backup configuration") || out != "" {
						t.Fatalf("unconfigured Linux backup must refuse without printing a usable unit: %q %v", out, err)
					}
				} else if err != nil || !strings.Contains(out, "[Service]") || strings.Contains(out, "<?xml") {
					t.Fatalf("Linux print entry did not choose systemd: %q %v", out, err)
				}
				entries, readErr := os.ReadDir(root)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("printing/refusing Linux plan changed files: %v %v", entries, readErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("print-only %s plan refused: %v", name, err)
			}
			node, err := readPolicyPlist([]byte(out))
			if err != nil {
				t.Fatal("stdout is not a plist:", err)
			}
			value, err := servicePlistValue(node)
			if err != nil {
				t.Fatal(err)
			}
			fields, ok := value.(map[string]any)
			if !ok {
				t.Fatal("plan is not one dictionary")
			}
			for key, want := range map[string]any{
				"Label": label, "UserName": "board_svc", "GroupName": "board_svc", "Umask": int64(63),
				"StandardOutPath":   filepath.Join(logs, name+".stdout.log"),
				"StandardErrorPath": filepath.Join(logs, name+".stderr.log"),
			} {
				if !reflect.DeepEqual(fields[key], want) {
					t.Errorf("%s = %#v, want %#v", key, fields[key], want)
				}
			}
			wantArgs := []any{program, "-dir", board}
			if backup {
				wantArgs = []any{program, "backup", "run", "--scheduled"}
				if fields["KeepAlive"] != nil || !reflect.DeepEqual(fields["StartCalendarInterval"],
					map[string]any{"Hour": int64(3), "Minute": int64(30)}) {
					t.Fatalf("backup must be a daily job, not a keep-alive loop: %#v", fields)
				}
			} else if fields["RunAtLoad"] != true || fields["KeepAlive"] != true {
				t.Fatal("server is not a boot-time keep-alive job")
			}
			if !reflect.DeepEqual(fields["ProgramArguments"], wantArgs) {
				t.Errorf("program arguments changed: %#v", fields["ProgramArguments"])
			}
			env, ok := fields["EnvironmentVariables"].(map[string]any)
			if !ok || env["HOME"] != home || env["DIBS_DIR"] != board {
				t.Fatalf("job lost its explicit home or board: %#v", env)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("printing a plan created files or directories: %v %v", entries, err)
			}
		})
	}
}

func TestSystemServicePlanRejectsUnsafeAndAmbiguousArguments(t *testing.T) {
	base := []string{
		"--system-service", "--user", "board_svc", "--group", "board_svc",
		"--home", "/var/empty/board-home", "--dir", "/var/empty/board", "--program", "/opt/dibs/dibd", "--log-dir", "/var/log/board",
	}
	for _, extra := range [][]string{
		{"--user", "root"},
		{"--group", "admin"},
		{"--user", "501"},
		{"--group", "wheel"},
		{"--program", "relative"},
		{"--dir", "/"},
		{"--home", "/tmp/a\nb"},
		{"--dir", "/tmp/a/../b"},
		{"--log-dir", "/var/empty/board"},
		{"--program", "/var/empty/board/dibd"},
		{"--program", "/var/empty/board-home/dibd"},
		{"--log-dir", "/var/empty/board/logs"},
		{"--program", "/var/empty"},
		{"--hour", "24"},
		{"--minute", "-1"},
		{"--install"},
		{"unexpected"},
		{"--help", "--unexpected"},
		{"--unexpected", "--help"},
	} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			out, err := captureStdout(t, func() error {
				return backupCmd(append([]string{"schedule"}, append(append([]string{}, base...), extra...)...))
			})
			if err == nil || out != "" {
				t.Fatalf("unsafe arguments produced a plan: %q %v", out, err)
			}
		})
	}
	for _, args := range [][]string{{"--system-service", "--help"}, {"--system-service", "-h"}} {
		out, err := captureStdout(t, func() error { return configure(args) })
		if err != nil || !strings.Contains(out, "change nothing") {
			t.Fatal("help requires account/path setup:", out, err)
		}
	}
}

func TestSystemServiceNeverPrintsAnUnsupportedDaemonArgument(t *testing.T) {
	root := t.TempDir()
	p := systemServicePlan{
		user: "board_svc", group: "board_svc", home: filepath.Join(root, "home"), dir: filepath.Join(root, "board"),
		program: filepath.Join(root, "programs", "dibd"), logs: filepath.Join(root, "logs"),
	}
	file := filepath.Join(root, "reviewed.plist")
	unsupported := strings.Replace(p.plist(), "</array>", "<string>-unsupported-fixture-mode</string></array>", 1)
	if err := os.WriteFile(file, []byte(unsupported), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSystemServiceFile(file, false); err == nil {
		t.Fatal("unimplemented daemon mode was recognized as supported")
	}
	args := []string{
		"--system-service", "--user", p.user, "--group", p.group, "--home", p.home,
		"--dir", p.dir, "--program", p.program, "--log-dir", p.logs,
	}
	out, err := captureStdout(t, func() error { return configure(append(args, "--unsupported-fixture-mode")) })
	if err == nil || out != "" {
		t.Fatal("renderer printed an unimplemented daemon flag", err, out)
	}
	out, err = captureStdout(t, func() error { return configure(args) })
	want := p.plist()
	if runtime.GOOS == "linux" {
		want = p.systemUnit()
	}
	if err != nil || out != want || strings.Contains(out, "-require-incident-floor") {
		t.Fatal("supported legacy plan was changed", err, out)
	}
	_, err = captureStdout(t, func() error {
		return backupCmd(append([]string{"schedule"}, append(args, "--require-incident-floor")...))
	})
	if err == nil {
		t.Fatal("backup CLI job accepted a daemon-only flag")
	}
}
