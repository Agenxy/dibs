// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/adminpw"
	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
	"github.com/agenxy/dibs/internal/testport"
)

// Enter through b.follow and the actual daemon's HTTPS gate, host issuance,
// enrollment, signed sessions, retained mail and delivery receipt. Only the
// local presenter is replaced. No production board or notification is used.
func TestHostHumanReenrollsAfterHostReissue(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	fixture := hostHumanRecoveryDaemon(t)
	origin, client, admin := fixture.joinURL, fixture.join, fixture.admin
	credential := admin(t, "add")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	installed := make(chan struct{})
	var installOnce sync.Once
	releaseWake := func() { installOnce.Do(func() { close(installed) }) }
	defer releaseWake()
	firstStream := make(chan struct{}, 1)
	streamEnded := make(chan struct{}, 1)
	rejected := make(chan struct{}, 1)
	posted := make(chan struct{}, 1)
	var enrollments, presentations, receipts atomic.Int32
	var wireMu sync.Mutex
	var originalSession string
	backend, err := url.Parse(origin)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(backend)
	proxy.Transport = client.Transport
	proxy.ModifyResponse = func(resp *http.Response) error {
		path := resp.Request.URL.Path
		if path == "/mcp" && isEventStream(resp) {
			// Keep wake reconnect out of the deliberate revoked-credential
			// interval. This schedules the fixture, not human recovery: the
			// real human stream still ends immediately on actual revocation.
			resp.Body = &hostRecoveryBody{ReadCloser: resp.Body, ended: func() {
				select {
				case <-installed:
				case <-resp.Request.Context().Done():
				}
			}}
		}
		if path == "/api/human/stream" && resp.StatusCode == http.StatusOK {
			select {
			case firstStream <- struct{}{}:
			default:
			}
			resp.Body = &hostRecoveryBody{ReadCloser: resp.Body, ended: func() {
				select {
				case streamEnded <- struct{}{}:
				default:
				}
			}}
		}
		if path == "/api/human/challenge" && resp.StatusCode == http.StatusUnauthorized {
			select {
			case rejected <- struct{}{}:
			default:
			}
		}
		if path == "/api/human/host-enroll" && resp.StatusCode == http.StatusOK {
			enrollments.Add(1)
		}
		if path == "/api/human/session" && resp.StatusCode == http.StatusOK {
			raw, rerr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if rerr != nil {
				return rerr
			}
			resp.Body = io.NopCloser(bytes.NewReader(raw))
			var out struct{ Session string }
			if err := json.Unmarshal(raw, &out); err != nil {
				return err
			}
			wireMu.Lock()
			if originalSession == "" {
				originalSession = out.Session
			}
			wireMu.Unlock()
		}
		if path == "/api/human/delivery" && resp.StatusCode == http.StatusOK {
			receipts.Add(1)
			select {
			case posted <- struct{}{}:
			default:
			}
		}
		return nil
	}
	hub := httptest.NewTLSServer(proxy)
	defer func() { cancel(); releaseWake(); hub.Close() }()
	profile := cliIPCProfile(t)
	pinAntigravityWakeHub(t, hub, profile, credential)
	key := deviceKey{file: filepath.Join(profile, "host-human.key")}
	publicBefore, err := key.Create()
	if err != nil {
		t.Fatal(err)
	}
	b := newWakeBridge(hub.URL, "fixture-host-marker", "human-recovery-host", nil)
	b.humanUI.available = func(context.Context) bool { return true }
	b.humanUI.key = func() (signer, error) { return key, nil }
	b.humanUI.ask = func(m humanask.Message) (humanask.Answer, error) {
		if m.Type != "notify" || m.Body != "pending during host reissue" {
			t.Errorf("unexpected retained message: type=%q body=%q", m.Type, m.Body)
		}
		presentations.Add(1)
		m.Receipt("posted")
		return humanask.Answer{}, nil
	}
	done := make(chan error, 1)
	go func() { done <- b.follow(ctx) }()
	defer func() {
		cancel()
		releaseWake()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("bridge ended: %v", err)
		}
	}()
	wait := func(ch <-chan struct{}, stage string) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("%s: enrollments=%d presentations=%d receipts=%d", stage,
				enrollments.Load(), presentations.Load(), receipts.Load())
		}
	}
	wait(firstStream, "setup: human stream never attached")
	if enrollments.Load() != 1 {
		t.Fatal("setup: presenter did not enroll exactly once")
	}
	admin(t, "revoke")
	wait(streamEnded, "setup: revocation did not close the actual human stream")
	renewed := admin(t, "add")
	if renewed == "" || renewed == credential {
		t.Fatal("setup: host credential was not reissued")
	}
	sender := antigravityWakeTool(t, hub, renewed, "register", map[string]any{
		"name": "recovery-sender", "nonce": "isolated-host-recovery-sender-nonce", "kind": "persistent",
	}, nil, false)
	antigravityWakeTool(t, hub, renewed, "check_in", map[string]any{"token": sender["token"]}, nil, false)
	antigravityWakeTool(t, hub, renewed, "send", map[string]any{
		"token": sender["token"], "to": "human", "type": "notify", "priority": "high",
		"body": "pending during host reissue",
	}, nil, false)
	if presentations.Load() != 0 {
		t.Fatal("setup: a revoked presenter received the pending message")
	}
	if err := importHostCredential(profile, bytes.NewBufferString(renewed)); err != nil {
		t.Fatal(err)
	}
	releaseWake()
	wait(rejected, "setup: old enrollment was not refused by the actual new issuance")
	wait(posted, "presenter never re-enrolled and posted retained mail after host reissue")
	if enrollments.Load() != 2 || presentations.Load() != 1 || receipts.Load() != 1 {
		t.Fatalf("recovery duplicated enrollment or posting: enrollments=%d presentations=%d receipts=%d",
			enrollments.Load(), presentations.Load(), receipts.Load())
	}
	publicAfter, err := key.Create()
	if err != nil || publicAfter != publicBefore {
		t.Fatal("recovery replaced the existing device key")
	}
	wireMu.Lock()
	oldSession := originalSession
	wireMu.Unlock()
	if oldSession == "" {
		t.Fatal("setup: no original session captured")
	}
	status, err := postJSONContext(ctx, hub.Client(), hub.URL+"/api/human/delivery", map[string]string{
		hostauth.Header: renewed, "Authorization": "Bearer " + oldSession,
	}, map[string]any{"serial": 1, "state": "posted"}, nil)
	if status != http.StatusUnauthorized || err == nil {
		t.Fatalf("re-enrollment revived original session: HTTP%d %v", status, err)
	}
}

// The only scheduling seam is delaying wake EOF until the operator's new
// fixture credential is installed. Human authentication and revocation remain
// the actual daemon's; this wrapper does not synthesize any HTTP result.
type hostRecoveryBody struct {
	io.ReadCloser
	ended func()
	once  sync.Once
}

func (b *hostRecoveryBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(b.ended)
	}
	return n, err
}

type hostHumanDaemonFixture struct {
	joinURL, mainURL, secret string
	dataDir                  string
	join, main               *http.Client
	admin                    func(testing.TB, string, ...string) string
	restart                  func(testing.TB) (int, int)
}

const seededJoinFixtureVersion = "0.0.0-join-fixture"

func hostHumanRecoveryDaemon(t *testing.T, seeds ...func(string)) hostHumanDaemonFixture {
	t.Helper()
	dir := cliIPCProfile(t)
	for _, seed := range seeds {
		seed(dir)
	}
	binary := filepath.Join(t.TempDir(), "dibd")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	var flags []string
	if len(seeds) != 0 {
		flags = append(flags, "-ldflags=-X github.com/agenxy/dibs/internal/build.Version="+seededJoinFixtureVersion)
	}
	buildCLIFixture(t, binary, "../dibd", flags...)
	const secret, password = "host-recovery-fixture-local-secret", "host-recovery-fixture-password"
	hash, err := adminpw.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"local.secret": secret, "admin.hash": hash} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	joinPort := testport.Reserve(t, "tcp", "127.0.0.1:0")
	config := fmt.Appendf(nil, "[join]\naddr = %q\n", joinPort.Addr)
	if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	origin := "https://" + port.Addr
	log, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := procexec.Command(t.Context(), binary, "-allow-parallel", "-dir", dir, "-addr", origin)
	cmd.Dir = dir
	cmd.Env = append(diagnosticFixtureEnv(dir, dir, origin), "DIBS_NOTIFY=off", "DIBS_TEST_FORBID_APP_OPEN=1")
	cmd.Stdout, cmd.Stderr = log, log
	prepare := procexec.Command(t.Context(), binary, "--help")
	prepare.Dir, prepare.Env = cmd.Dir, cmd.Env
	testexec.PrepareExecutable(t, prepare)
	port.Release(t)
	joinPort.Release(t)
	if err := cmd.Start(); err != nil {
		_ = log.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if err := <-done; err != nil {
			t.Logf("isolated recovery daemon stopped: %v", err)
		}
		_ = log.Close()
		if t.Failed() {
			out, _ := os.ReadFile(filepath.Join(dir, "daemon.log"))
			t.Logf("isolated daemon log: %s", out)
		}
	})
	client := &http.Client{Timeout: 3 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	deadline := time.Now().Add(10 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		ca, err := os.ReadFile(filepath.Join(dir, "tls-ca.pem"))
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(ca) {
			t.Fatal("setup: invalid fixture CA")
		}
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool}}
		resp, err := client.Get(origin + "/livez")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatal("setup: actual fixture daemon did not become ready")
	}
	admin := func(t testing.TB, action string, host ...string) string {
		t.Helper()
		hostID := "human-recovery-host"
		if len(host) != 0 {
			hostID = host[0]
		}
		var out struct{ Credential string }
		status, err := postJSON(client, origin+"/api/admin/host-credentials", map[string]string{
			"X-Dibs-Local": secret, "X-Dibs-Admin": password,
		}, map[string]string{"action": action, "host_id": hostID, "label": "Recovery fixture"}, &out)
		if err != nil || status != http.StatusOK {
			t.Fatalf("setup: host %s: HTTP%d %v", action, status, err)
		}
		return out.Credential
	}
	joinTLS := client.Transport.(*http.Transport).Clone()
	joinTLS.TLSClientConfig.ServerName = boardconfig.JoinTLSName
	joinClient := &http.Client{Transport: joinTLS}
	t.Cleanup(joinClient.CloseIdleConnections)
	// The fixture owns the replacement process until its own cleanup. The
	// caller owns failures, but must not shorten the daemon's lifetime.
	ownerContext := t.Context()
	restart := func(t testing.TB) (int, int) {
		t.Helper()
		old := cmd.Process.Pid
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Logf("scratch hub shutdown: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("scratch join hub did not stop after SIGTERM")
		}
		client.CloseIdleConnections()
		joinClient.CloseIdleConnections()
		previous := cmd
		cmd = procexec.Command(ownerContext, binary, "-allow-parallel", "-dir", dir, "-addr", origin)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = previous.Dir, previous.Env, log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done = make(chan error, 1)
		replacement, exited := cmd, done
		go func() { exited <- replacement.Wait() }()
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			resp, err := client.Get(origin + "/livez")
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return old, cmd.Process.Pid
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("restarted scratch hub did not become ready")
		return old, 0
	}
	return hostHumanDaemonFixture{
		dataDir: dir,
		restart: restart,
		joinURL: "https://" + joinPort.Addr, mainURL: origin, secret: secret, join: joinClient, main: client, admin: admin,
	}
}
