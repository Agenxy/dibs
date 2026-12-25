// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

type sourceRollbackFixture struct {
	root, clone, dest, board, home, addr, id, secret, flags string
	env                                                     []string
	server                                                  *httptest.Server
	mu                                                      sync.Mutex
	registered                                              bool
	approvalRequired                                        bool
	daemon                                                  *exec.Cmd
	done                                                    chan error
	ctx                                                     context.Context
}

func newSourceRollbackFixture(t *testing.T) *sourceRollbackFixture {
	t.Helper()
	ctx, cancel := testexec.BuildContext(t, 5*time.Minute)
	t.Cleanup(cancel)
	if deadline, ok := t.Deadline(); ok {
		withCleanup, finish := context.WithDeadline(ctx, deadline.Add(-time.Minute))
		ctx = withCleanup
		t.Cleanup(finish)
	}
	private, err := os.MkdirTemp("", "dibs934-")
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(private)
	if err != nil {
		_ = os.RemoveAll(private)
		t.Fatal(err)
	}
	f := &sourceRollbackFixture{root: root, ctx: ctx}
	f.clone, f.dest = filepath.Join(root, "repo"), filepath.Join(root, "installed")
	f.home, f.board = filepath.Join(root, "home"), filepath.Join(root, "board")
	hash := sha256.Sum256([]byte(root))
	f.id = fmt.Sprintf("org.agenxy.dibs.fixture.%x", hash[:8])
	t.Cleanup(func() { f.close(t) })
	key := make([]byte, 24)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	f.secret = hex.EncodeToString(key)
	for _, path := range []string{f.home, f.board, f.dest} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	installCommand(t, ctx, "../..", nil, "git", "clone", "--quiet", "--no-local", ".", f.clone)
	installCommand(t, ctx, f.clone, nil, "mise", "trust")
	installCommand(t, ctx, f.clone, nil, "mise", "install")
	for _, name := range []string{"GOCACHE", "GOMODCACHE"} {
		if os.Getenv(name) == "" {
			value := installCommand(t, ctx, f.clone, nil, "go", "env", name)
			t.Setenv(name, strings.TrimSpace(value))
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addr = listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.service))
	f.flags = f.installOverlay(t)
	bin := filepath.Join(root, "no-host-harnesses")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"supgang", "remap", "codex", "claude", "opencode", "pi", "gemini"} {
		if err := os.Symlink("/usr/bin/false", filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	f.env = append(isolatedInstallEnv(root, f.flags), "CODEX_HOME="+filepath.Join(root, "codex"),
		"XDG_CONFIG_HOME="+filepath.Join(f.home, ".config"), "CLAUDE_CONFIG_DIR="+filepath.Join(root, "claude"),
		"DIBS_NO_UPDATE_CHECK=1", "DIBS_ALLOW_PARALLEL=1", "CODEX_THREAD_ID=", "CODEX_SESSION_ID=", "CLAUDE_SESSION_ID=",
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.checkSandbox(t)
	return f
}

func (f *sourceRollbackFixture) checkSandbox(t *testing.T) {
	t.Helper()
	probe := filepath.Join(f.root, "probe", "Dibs.app", "Contents", "MacOS", "dibs-notify")
	if err := os.MkdirAll(filepath.Dir(probe), 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(probe, body, 0o700); err != nil {
		t.Fatal(err)
	}
	testexec.PrepareExecutable(t, exec.Command(probe, "-test.run=^$"))
	allowed := procexec.Command(f.ctx, "/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", probe, "-test.run=^$")
	if out, err := allowed.CombinedOutput(); err != nil {
		t.Fatalf("native sandbox allowed control failed: %v %s", err, out)
	}
	if out, err := f.command(probe, "-test.run=^$").CombinedOutput(); err == nil {
		t.Fatalf("native helper fence did not refuse its harmless control: %s", out)
	}
}

func (f *sourceRollbackFixture) service(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Fixture-Key") != f.secret || r.Method != http.MethodPost {
		http.Error(w, "private fixture request refused", http.StatusForbidden)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/status":
	case "/unregister":
		f.registered = false
	case "/register":
		if !f.approvalRequired {
			if err := f.startDaemonLocked(); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		f.registered = true
	case "/approve":
		if !f.registered || !f.approvalRequired {
			http.Error(w, "no pending service registration to approve", http.StatusConflict)
			return
		}
		f.approvalRequired = false
		if err := f.startDaemonLocked(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	default:
		http.Error(w, "unknown fixture service request", http.StatusBadRequest)
		return
	}
	state := "not-registered"
	if f.registered {
		state = "enabled"
		if f.approvalRequired {
			state = "requires-approval"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": state})
}

// The mock ServiceManagement owner invokes this after registration or approval,
// never a second configure command. All accesses are under f.mu.
func (f *sourceRollbackFixture) startDaemonLocked() error {
	if f.daemon != nil {
		select {
		case err := <-f.done:
			if err != nil {
				return fmt.Errorf("previous private daemon failed: %w", err)
			}
		default:
			return fmt.Errorf("fixture still owns a live daemon")
		}
	}
	if err := f.checkPrivateIdentity(); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(f.root, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	cmd := f.command(filepath.Join(f.dest, "dibd"), "-dir", f.board, "-addr", f.addr, "-allow-parallel")
	cmd.Stdout, cmd.Stderr = log, log
	err = cmd.Start()
	_ = log.Close()
	if err != nil {
		return err
	}
	f.daemon, f.done = cmd, make(chan error, 1)
	done := f.done
	go func() { done <- cmd.Wait(); close(done) }()
	return nil
}

func (f *sourceRollbackFixture) policy() string {
	// No consent, notification or presence helper from any copied generation
	// may execute. The private Go daemon is the only bundled process allowed.
	return `(version 1)(allow default)(deny process-exec (regex #".*/(dibs-notify|dibs-presence)$"))`
}

func (f *sourceRollbackFixture) command(name string, args ...string) *exec.Cmd {
	cmd := procexec.Command(f.ctx, "/usr/bin/sandbox-exec", append([]string{"-p", f.policy(), name}, args...)...)
	cmd.Dir, cmd.Env = f.clone, f.env
	return cmd
}

func (f *sourceRollbackFixture) run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := f.command(name, args...).CombinedOutput()
	if err != nil {
		log, _ := os.ReadFile(filepath.Join(f.root, "daemon.log"))
		t.Fatalf("private %s failed: %v\n%s\nDAEMON:\n%s", name, err, out, log)
	}
	return string(out)
}

func (f *sourceRollbackFixture) checkPrivateIdentity() error {
	app := filepath.Join(f.dest, "Dibs.app")
	body, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		return err
	}
	want := "<key>CFBundleIdentifier</key><string>" + f.id + "</string>"
	if !strings.Contains(string(body), want) {
		return fmt.Errorf("private bundle identity was not read back as %s", f.id)
	}
	body, err = os.ReadFile(filepath.Join(app, "Contents", "Library", "LaunchAgents", f.id+".daemon.plist"))
	if err != nil {
		return err
	}
	if !strings.Contains(string(body), "<key>Label</key><string>"+f.id+".daemon</string>") {
		return fmt.Errorf("private service label was not read back")
	}
	return nil
}

func (f *sourceRollbackFixture) close(t *testing.T) {
	t.Helper()
	if f.server != nil {
		f.server.Close()
	}
	f.mu.Lock()
	cmd, done := f.daemon, f.done
	f.mu.Unlock()
	if cmd != nil {
		select {
		case err := <-done:
			if err != nil {
				t.Error("private daemon exited:", err)
			}
		default:
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case err := <-done:
				if err != nil {
					t.Error("private daemon shutdown:", err)
				}
			case <-time.After(20 * time.Second):
				t.Error("private daemon did not stop within its cleanup deadline")
				_ = cmd.Process.Kill()
				if err := <-done; err != nil {
					t.Logf("forced cleanup reaped the failed daemon: %v", err)
				}
			}
		}
	}
	if err := os.RemoveAll(f.root); err != nil {
		t.Error("remove private install fixture:", err)
	}
	assertNoPrivateNativeEntries(t, f.id)
}

func assertNoPrivateNativeEntries(t *testing.T, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	label := fmt.Sprintf("gui/%d/%s.daemon", os.Getuid(), id)
	out, err := procexec.Command(ctx, "/bin/launchctl", "print", label).CombinedOutput()
	missing := strings.ToLower(string(out))
	if err == nil || !strings.Contains(missing, "could not find service") && !strings.Contains(missing, "could not find domain") {
		t.Errorf("private launchd absence is unproved: %v %s", err, out)
	}
	const registrar = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
	out, err = procexec.Command(ctx, registrar, "-dump").Output()
	if err != nil {
		t.Error("prompt-free LaunchServices read failed:", err)
	} else if strings.Contains(string(out), id) {
		t.Errorf("LaunchServices retained private fixture id %s", id)
	}
}
