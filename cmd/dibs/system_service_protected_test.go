// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestProtectedSystemServiceRealCLIPlan(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("native Linux protected CLI is covered by TestLinuxSystemServiceRealCLIPrintOnly; frozen XML renderer remains covered on every Unix host")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "dibs")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	buildCLIFixture(t, binary, ".")
	p := systemServicePlan{
		user: "board_svc", group: "board_svc", home: filepath.Join(root, "home"),
		dir: filepath.Join(root, "board"), program: filepath.Join(root, "program", "dibd"), logs: filepath.Join(root, "logs"),
	}
	args := []string{
		"configure", "--system-service", "--user", p.user, "--group", p.group,
		"--home", p.home, "--dir", p.dir, "--program", p.program, "--log-dir", p.logs,
	}
	for _, protected := range []bool{false, true} {
		argv := append([]string{}, args...)
		if protected {
			argv = append(argv, "--require-incident-floor")
		}
		cmd := procexec.Command(t.Context(), binary, argv...)
		cmd.Env = diagnosticFixtureEnv(filepath.Join(root, "client"), filepath.Join(root, "unrelated"), "127.0.0.1:1")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("protected=%t real renderer: %v: %s", protected, err, stderr.String())
		}
		want := protectedSystemXML(frozenOrdinarySystemXML(p), protected)
		if stdout.String() != want {
			t.Fatalf("protected=%t XML changed beyond daemon-only flag:\n%s", protected, stdout.String())
		}
		if protected {
			checkProtectedPlanCustodyOrder(t, stderr.String())
		} else if strings.Contains(stderr.String(), "-enroll-incident-custody") {
			t.Fatal("ordinary plan printed a protected custody step")
		}
	}
	if _, err := os.Stat(p.dir); !os.IsNotExist(err) {
		t.Fatal("print-only plan touched the board", err)
	}
}

func checkProtectedPlanCustodyOrder(t *testing.T, instructions string) {
	t.Helper()
	position := 0
	for _, step := range []string{
		"already protected",
		"dibd -dir <stopped-source> -incident-cut",
		"dibd -dir <stopped-destination> -enroll-incident-custody <enrollment.json> -custodian-pin <verified-public-pin>",
		"dibd -dir <stopped-destination> -convert-incident-floor",
		"New empty boards initialize on their first protected daemon start.",
		"dibd -dir <new-protected-board> -incident-enrollment-cut",
		"install the signed enrollment on",
	} {
		index := strings.Index(instructions[position:], step)
		if index < 0 {
			t.Fatalf("protected plan omitted or reordered %q:\n%s", step, instructions)
		}
		position += index + len(step)
	}
}

// Freeze the ordinary bytes from PR944's 3727599d, independently of the
// current renderer. Only isolated fixture paths are substituted.
func frozenOrdinarySystemXML(p systemServicePlan) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>org.agenxy.dibs.system</string>
  <key>UserName</key><string>%s</string>
  <key>GroupName</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>-dir</string><string>%s</string></array>
  <key>EnvironmentVariables</key><dict>
    <key>HOME</key><string>%s</string>
    <key>DIBS_DIR</key><string>%s</string>
    <key>PATH</key><string>/usr/bin:/bin:/usr/sbin:/sbin</string>
    <key>DIBS_SERVICE_LOG</key><string>1</string>
  </dict>
  <key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
  <key>Umask</key><integer>63</integer>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, xmlText(p.user), xmlText(p.group), xmlText(p.program), xmlText(p.dir), xmlText(p.home), xmlText(p.dir),
		xmlText(filepath.Join(p.logs, "server.stdout.log")), xmlText(filepath.Join(p.logs, "server.stderr.log")))
}

func protectedSystemXML(body string, protected bool) string {
	if protected {
		return strings.Replace(body, "</array>", "<string>-require-incident-floor</string></array>", 1)
	}
	return body
}

func TestProtectedSystemServiceRecognizedByCommandGuards(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system service recognition")
	}
	p := systemServiceFixture(t)
	if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(protectedSystemXML(p.plist(), true)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"stop"}, {"upgrade", "--dry-run"}, {"configure", "--service"}} {
		_, err := captureStdout(t, func() error { return runCLICommand(args) })
		if err == nil || !strings.Contains(err.Error(), "refused BEFORE") || strings.Contains(err.Error(), "cannot identify") {
			t.Fatalf("protected plan was not recognized by %v: %v", args, err)
		}
	}
}

func TestProtectedSystemServiceDoctorThroughCommand(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system service recognition")
	}
	for _, tc := range []struct {
		name                        string
		fileProtected, jobProtected bool
		mode, want, level           string
	}{
		{"ordinary", false, false, "legacy", "serving system daemon reports ordinary startup", "warning"},
		{"protected", true, true, "protected", "protected startup verified by the serving daemon", "ok"},
		{"server-mismatch", true, true, "legacy", "system startup protection differs from service file", "problem"},
		{"reverse-server-mismatch", false, false, "protected", "system startup protection differs from service file", "problem"},
		{"unknown-protected", true, true, "", "system startup protection differs from service file", "problem"},
		{"unknown-ordinary", false, false, "", "serving system daemon startup protection not checked", "warning"},
		{"foreign-node", true, true, "protected", "system listener serves a different board", "problem"},
		{"job-mismatch", true, false, "protected", "loaded system arguments differ from file", "problem"},
		{"reverse-job-mismatch", false, true, "legacy", "loaded system arguments differ from file", "problem"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := systemServiceFixture(t)
			if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(protectedSystemXML(p.plist(), tc.fileProtected)), 0o600); err != nil {
				t.Fatal(err)
			}
			prior := readSystemServiceJob
			priorExecutable, priorIdentity := systemProcessExecutable, systemProcessIdentity
			t.Cleanup(func() {
				readSystemServiceJob = prior
				systemProcessExecutable, systemProcessIdentity = priorExecutable, priorIdentity
			})
			systemProcessExecutable = func(int) (string, error) { return p.program, nil }
			systemProcessIdentity = func(int) (systemServiceIdentity, error) {
				return systemServiceIdentity{}, errors.New("fixture: account evidence unavailable")
			}
			readSystemServiceJob = func(label string, _ time.Duration) ([]byte, error) {
				if label != p.label() {
					return nil, errAppServiceNotLoaded
				}
				body := string(systemLoadedFixture(p))
				if tc.jobProtected {
					body = strings.Replace(body, "\t}\n\tenvironment", "\t\t-require-incident-floor\n\t}\n\tenvironment", 1)
				}
				return []byte(body), nil
			}
			if err := os.Mkdir(p.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			seedOfflineUpgradeBoard(t, p.dir)
			secret := strings.Repeat("a", 64)
			if err := os.WriteFile(filepath.Join(p.dir, "local.secret"), []byte(secret), 0o600); err != nil {
				t.Fatal(err)
			}
			server := newLocalTestServer(t, p.dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/board" || r.Header.Get("X-Dibs-Local") != secret {
					t.Error("doctor did not use authenticated selected-board endpoint")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set(incidentfloor.ModeHeader, tc.mode)
				node := "app-fixture"
				if tc.name == "foreign-node" {
					node = "foreign-fixture"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"node": node, "serial": 2})
			}))
			defer server.Close()
			t.Setenv("DIBS_ADDR", server.URL)
			out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			var report doctorReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err, out)
			}
			if tc.name == "foreign-node" && strings.Contains(out, "protected startup verified by the serving daemon") {
				t.Fatal("foreign board's header was trusted as selected-board evidence", out)
			}
			for _, check := range report.Checks {
				if check.Level == tc.level && strings.Contains(check.What, tc.want) {
					return
				}
			}
			t.Fatalf("production doctor missed %s %q: %s", tc.level, tc.want, out)
		})
	}
}

func TestProtectedSystemServiceMalformedFlagsStayRefused(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system service recognition")
	}
	p := systemServiceFixture(t)
	body := p.plist()
	flag := "<string>-require-incident-floor</string>"
	for name, invalid := range map[string]string{
		"duplicate": strings.Replace(body, "</array>", flag+flag+"</array>", 1),
		"misplaced": strings.Replace(body, "<string>-dir</string>", flag+"<string>-dir</string>", 1),
		"false":     strings.Replace(body, "</array>", "<string>-require-incident-floor=false</string></array>", 1),
		"unknown":   strings.Replace(body, "</array>", flag+"<string>-unknown</string></array>", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(invalid), 0o600); err != nil {
				t.Fatal(err)
			}
			// This case exercises only stop: enter its production command,
			// not the multi-command test helper's unrelated backup fallback.
			_, err := captureStdout(t, func() error { return stop(nil) })
			if err == nil || !strings.Contains(err.Error(), "cannot identify system/") {
				t.Fatal("malformed arguments bypassed canonical plan recognition", err)
			}
		})
	}
}
