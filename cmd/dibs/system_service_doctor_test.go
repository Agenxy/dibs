// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
)

func systemLoadedFixture(p systemServicePlan) []byte {
	var out strings.Builder
	fmt.Fprintf(&out, "system/%s = {\n", p.label())
	for key, value := range map[string]string{
		"path":    filepath.Join(systemLaunchDaemons, p.label()+".plist"),
		"program": p.program, "username": p.user, "stdout path": filepath.Join(p.logs, p.logPrefix()+".stdout.log"),
		"stderr path": filepath.Join(p.logs, p.logPrefix()+".stderr.log"), "umask": "77", "pid": "12345", "state": "running",
	} {
		fmt.Fprintf(&out, "\t%s = %s\n", key, value)
	}
	out.WriteString("\targuments = {\n")
	for _, arg := range p.arguments() {
		fmt.Fprintf(&out, "\t\t%s\n", arg)
	}
	out.WriteString("\t}\n\tenvironment = {\n")
	for key, value := range map[string]string{"HOME": p.home, "DIBS_DIR": p.dir, "DIBS_SERVICE_LOG": "1"} {
		fmt.Fprintf(&out, "\t\t%s => %s\n", key, value)
	}
	out.WriteString("\t}\n}\n")
	return []byte(out.String())
}

func TestSystemServiceDoctorUsesLoadedAccountAndNamesUnknowns(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS service recognition")
	}
	for _, scenario := range []string{"root", "admin", "unknown-account", "missing-pid", "mismatch", "unloaded", "storage", "duplicate"} {
		t.Run(scenario, func(t *testing.T) {
			p := systemServiceFixture(t)
			reader, identity, executable := readSystemServiceJob, systemProcessIdentity, systemProcessExecutable
			t.Cleanup(func() {
				readSystemServiceJob, systemProcessIdentity, systemProcessExecutable = reader, identity, executable
			})
			systemProcessExecutable = func(int) (string, error) { return p.program, nil }
			readSystemServiceJob = func(label string, _ time.Duration) ([]byte, error) {
				if label != p.label() || scenario == "unloaded" {
					return nil, errAppServiceNotLoaded
				}
				body := systemLoadedFixture(p)
				if scenario == "missing-pid" {
					body = []byte(strings.Replace(string(body), "\tpid = 12345\n", "", 1))
				}
				if scenario == "mismatch" {
					body = []byte(strings.Replace(string(body), "\tprogram = "+p.program, "\tprogram = /wrong/dibd", 1))
				}
				return body, nil
			}
			systemProcessIdentity = func(pid int) (systemServiceIdentity, error) {
				if pid != 12345 {
					t.Fatal("doctor used a nested or guessed pid", pid)
				}
				switch scenario {
				case "root":
					return systemServiceIdentity{uid: "0", gid: "0"}, nil
				case "admin":
					return systemServiceIdentity{uid: "4242", gid: "4242", groups: []string{"80"}}, nil
				case "storage":
					return systemServiceIdentity{uid: "4242", gid: "4242", groups: []string{"4242"}}, nil
				default:
					return systemServiceIdentity{}, errors.New("fixture account unavailable")
				}
			}
			if scenario == "duplicate" {
				if err := paths.WriteServiceDirectory(p.dir); err != nil {
					t.Fatal(err)
				}
			}
			out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			var result doctorReport
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err, out)
			}
			want := map[string]string{
				"root": "runs as root or an admin", "admin": "runs as root or an admin",
				"unknown-account": "running system daemon account not checked", "mismatch": "loaded system program differs",
				"missing-pid": "running system daemon account not checked",
				"unloaded":    "job is not loaded", "storage": "system program or an ancestor is unprotected or not checked",
				"duplicate": "system and per-user service both name",
			}[scenario]
			if !strings.Contains(out, want) || !strings.Contains(out, "not the per-user service") {
				t.Fatal("doctor missed the system-service evidence:", want, out)
			}
			if scenario == "unloaded" {
				store := boardbackup.UpgradeStore(p.dir)
				if !strings.Contains(out, "system board pre-upgrade copy directory is missing: "+store) ||
					!strings.Contains(out, "startup can refuse before writing reader requirements") {
					t.Fatal("doctor missed the upgrade-cut directory while the system job was down:", out)
				}
				if _, err := os.Lstat(store); !os.IsNotExist(err) {
					t.Fatalf("doctor created the missing upgrade-cut directory: %v", err)
				}
			}
			for _, stale := range []string{"daemon has never run", "start it with `dibd`", "comes back at login", "no service is registered"} {
				if strings.Contains(out, stale) {
					t.Error("system doctor gave per-user diagnosis:", stale)
				}
			}
		})
	}
}

func TestSystemServiceProgramChecksEveryAncestor(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix ownership")
	}
	// The fixture is a canonical native executable, not a promise that a
	// distribution installs true as a regular file rather than a symlink.
	// Keep every-ancestor coverage on both Unix hosts; production still
	// rejects aliases instead of silently resolving an administrator's path.
	program, err := filepath.EvalSymlinks("/usr/bin/true")
	if err != nil {
		t.Fatal("setup: resolve native executable", err)
	}
	info, err := os.Lstat(program)
	if err != nil {
		t.Fatal("setup: native executable unavailable", err)
	}
	uid, _, known := systemFileIDs(info)
	if !known || uid != 0 || !info.Mode().IsRegular() {
		t.Fatalf("setup: native executable %q is not a root-owned regular file: mode=%s uid=%d known=%t",
			program, info.Mode(), uid, known)
	}
	t.Logf("canonical native executable fixture: path=%s mode=%s uid=%d", program, info.Mode(), uid)
	old := systemACLCheck
	t.Cleanup(func() { systemACLCheck = old })
	who := systemServiceIdentity{uid: "4242", gid: "4242", groups: []string{"4242"}}
	systemACLCheck = func(string) error { return nil }
	if err := systemProgramProtection(program, who); err != nil {
		t.Fatal("setup: canonical native executable or its ancestors are not protected", err)
	}
	alias := filepath.Join(t.TempDir(), "program-alias")
	if err := os.Symlink(program, alias); err != nil {
		t.Fatal(err)
	}
	if err := systemProgramProtection(alias, who); err == nil || !strings.Contains(err.Error(), "symlink protection") {
		t.Fatal("resolving the fixture weakened production alias refusal", err)
	}
	for current := program; ; current = filepath.Dir(current) {
		fault := current
		seen := false
		systemACLCheck = func(path string) error {
			if path == fault {
				seen = true
				return errors.New("ACL not checked: deliberate ancestor control")
			}
			return nil
		}
		err := systemProgramProtection(program, who)
		if err == nil || !seen || !strings.Contains(err.Error(), "deliberate ancestor control") {
			t.Fatalf("program protection skipped %s: seen=%t error=%v", fault, seen, err)
		}
		if current == filepath.Dir(current) {
			break
		}
	}
}

func TestSystemServicePrivatePathChecksOwnershipModesAndACL(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix ownership")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "private-key")
	if err := os.WriteFile(path, []byte("fixture key"), 0o600); err != nil {
		t.Fatal(err)
	}
	who := systemServiceIdentity{uid: strconv.Itoa(os.Getuid()), gid: strconv.Itoa(os.Getgid())}
	acl := systemACLCheck
	t.Cleanup(func() { systemACLCheck = acl })
	systemACLCheck = func(string) error { return nil }
	if err := systemPrivatePath(path, who, false); err != nil {
		t.Fatal("private fixture rejected:", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := systemPrivatePath(path, who, false); err == nil {
		t.Fatal("world-readable key passed")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	systemACLCheck = func(string) error { return errors.New("ACL not checked: fixture read denied") }
	if err := systemPrivatePath(path, who, false); err == nil || !strings.Contains(err.Error(), "not checked") {
		t.Fatal("unreadable ACL passed or lost uncertainty:", err)
	}
	systemACLCheck = func(string) error { return nil }
	who.uid = "4294967294"
	if err := systemPrivatePath(path, who, false); err == nil {
		t.Fatal("wrong owner passed")
	}
}

func TestSystemServiceLoadedParserRejectsNestedAndDuplicateEvidence(t *testing.T) {
	p := systemServicePlan{
		user: "board_svc", group: "board_svc", home: "/fixture/home", dir: "/fixture/board",
		program: "/fixture/bin/dibd", logs: "/fixture/logs",
	}
	body := string(systemLoadedFixture(p))
	for _, corrupt := range []string{
		strings.Replace(body, "system/"+p.label(), "gui/4242/"+p.label(), 1),
		strings.Replace(body, "\tpid = 12345", "\tpid = 12345\n\tpid = 54321", 1),
	} {
		if _, err := parseSystemLoadedJob([]byte(corrupt), p.label()); err == nil {
			t.Fatal("ambiguous or foreign job accepted")
		}
	}
	job, err := parseSystemLoadedJob([]byte(strings.Replace(body, "\tpid = 12345", "\tnested = {\n\t\tpid = 12345\n\t}", 1)), p.label())
	if err != nil || job.fields["pid"] != "" {
		t.Fatal("nested pid counted as the job's owner", err)
	}
}

func TestSystemServiceDoctorChecksReadableBoardThroughProductionEntry(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS service recognition")
	}
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprint(mismatch), func(t *testing.T) {
			p := systemServiceFixture(t)
			if err := os.Mkdir(p.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			seedOfflineUpgradeBoard(t, p.dir)
			if err := os.WriteFile(filepath.Join(p.dir, "local.secret"), []byte(strings.Repeat("a", 64)), 0o600); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			server := newLocalTestServer(t, p.dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/board" || r.Header.Get("X-Dibs-Local") != strings.Repeat("a", 64) {
					t.Error("system doctor used wrong endpoint or credential")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				requests.Add(1)
				node := "app-fixture"
				if mismatch {
					node = "different-fixture-board"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"node": node, "serial": 2})
			}))
			defer server.Close()
			t.Setenv("DIBS_ADDR", server.URL)
			out, _ := captureStdout(t, func() error { return doctor([]string{"--json"}) })
			want := "authenticated system board answers with the expected node at serial 2"
			if mismatch {
				want = "system listener serves a different board"
			}
			if requests.Load() == 0 || !strings.Contains(out, want) || !strings.Contains(out, "ledger chain intact") {
				t.Fatal("production doctor skipped readable system board evidence", requests.Load(), want, out)
			}
		})
	}
}
