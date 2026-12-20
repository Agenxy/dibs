// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/humankey"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

// An independently built predecessor must refuse the automatic key while
// still accepting its legacy-key control. No source-level imitation of the
// old handler can prove downgrade safety. This fixture posts no notices.
func TestActualOldHumanReaderIgnoresAutomaticHostKeys(t *testing.T) {
	old := os.Getenv("DIBS_TEST_HUMAN_OLD_DAEMON")
	if old == "" {
		t.Skip("set DIBS_TEST_HUMAN_OLD_DAEMON to the independently built predecessor")
	}
	dir := privateDaemonFixtureDir(t)
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), fmt.Appendf(nil, "addr = %q\n", port.Addr), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte("fixture-only-old-human-reader-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	pub := func() string {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(der)
	}
	legacy, err := humankey.NewStore(dir).Add(pub(), "legacy control", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	auto, err := humankey.NewHostStore(dir).AddHost(pub(), "joined-laptop", 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	log, err := os.Create(filepath.Join(dir, "old-reader.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd := procexec.Command(ctx, old, "--dir", dir, "--allow-parallel")
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_NOTIFY=off")
	cmd.Stdout, cmd.Stderr = log, log
	port.Release(t)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waited := false
	defer func() {
		cancel()
		if !waited {
			if err := <-done; err != nil {
				t.Logf("old reader stopped after cancellation: %v", err)
			}
		}
		if t.Failed() {
			b, _ := os.ReadFile(log.Name())
			t.Log(string(b))
		}
	}()
	client := &http.Client{Timeout: time.Second}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+port.Addr+"/livez", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, rerr := client.Do(req)
		if rerr == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("old daemon did not become ready")
		case err := <-done:
			waited = true
			t.Fatalf("old daemon exited before ready: %v", err)
		case <-tick.C:
		}
	}
	for _, control := range []struct {
		key    string
		status int
	}{{legacy.ID, http.StatusOK}, {auto.ID, http.StatusUnauthorized}} {
		body, _ := json.Marshal(map[string]string{"key": control.key})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+port.Addr+"/api/human/challenge", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != control.status {
			t.Fatalf("actual old reader key %s: HTTP%d, want %d", control.key, resp.StatusCode, control.status)
		}
	}
}
