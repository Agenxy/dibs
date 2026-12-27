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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/humanauthoritytest"
	"github.com/agenxy/dibs/internal/humankey"
	"github.com/agenxy/dibs/internal/ledger"
)

type authorityRelayFixture struct {
	*relayHarness
	api *humanAPI
	key humankey.Key
	now time.Time
}

// The fixture has historical legacy/machine material, not an independently
// enrolled helper or seat. Its protected policy is fixed before Run. The real
// transport still authenticates the joined credential; no context is forged.
func newAuthorityRelayFixture(t *testing.T, joined bool) *authorityRelayFixture {
	t.Helper()
	isolateAuthorityContractHome(t)
	useFastRequestPasswordHash(t)
	now := time.Now()
	const node, host = "authority-http-fixture", "fixture-joined-host"
	logDir := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(logDir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(logDir, "ledger.jsonl"), node, box)
	if err != nil {
		t.Fatal(err)
	}
	credential, verifier, err := hostauth.New()
	if err != nil {
		t.Fatal(err)
	}
	st := core.NewState(node, core.DefaultLimits())
	op := &core.Op{
		Kind: core.OpHostCredentialAdd, HostAdmin: true,
		HostCredential: &core.HostCredential{HostID: host, Label: "fixture", Verifier: verifier},
	}
	if err := st.Admit(op); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Apply(op, now); err != nil {
		t.Fatal(err)
	}
	if err := led.Append(st.Serial, now, op); err != nil {
		t.Fatal(err)
	}
	// Construct over the actual replay, not state seeded without a ledger.
	st = core.NewState(node, core.DefaultLimits())
	_, err = led.Replay(st)
	if err != nil || st.HostCredentials[host].Generation == 0 {
		t.Fatal("fixture host issuance did not replay")
	}
	eng := humanauthoritytest.NewEngine(st, led, nil,
		core.HumanAuthorityPolicy{Protected: true, BoardID: node, Generation: 1})
	eng.SetHumanNotifier(noHubHumanScreen{t: t})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); eng.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done; _ = led.Close() })
	dir := t.TempDir()
	hash, err := requestPasswordHash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "admin.hash"), []byte(hash), 0o600); err != nil {
		t.Fatal(err)
	}
	const secret = "fixture-local-secret"
	gate := newAuthGate(secret, filepath.Join(dir, "admin.hash"), "127.0.0.1:4777")
	gate.hostCredentials = eng
	if status, _, _ := gate.checkAdmin("correct horse"); status != 0 {
		t.Fatal("fixture legacy password does not actually verify")
	}
	mux := http.NewServeMux()
	api := registerHumanAPI(mux, eng, gate, dir)
	api.now = func() time.Time { return now }
	registerHostIdentityAPI(mux, node)
	server := httptest.NewTLSServer(gate.wrap(mux))
	t.Cleanup(server.Close)
	priv, pub := authorityRelayKey(t)
	h := &relayHarness{
		t: t, eng: eng, url: server.URL, client: server.Client(),
		priv: priv, pub: pub, secret: secret, dir: dir,
	}
	var key humankey.Key
	if joined {
		h.host = credential
		key, err = api.hostKeys.AddHost(pub, host, st.HostCredentials[host].Generation, now)
	} else {
		key, err = api.keys.Add(pub, "fixture legacy key", now)
	}
	if err != nil || key.ID == "" {
		t.Fatal("fixture key was not stored")
	}
	h.key = key.ID
	f := &authorityRelayFixture{relayHarness: h, api: api, key: key, now: now}
	if joined {
		status, out := f.call(http.MethodGet, hostauth.IdentityPath, nil, nil)
		if status != http.StatusOK || out["host_id"] != host {
			t.Fatal("fixture joined transport did not actually authenticate its host")
		}
	}
	return f
}

func authorityRelayKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return priv, base64.StdEncoding.EncodeToString(der)
}

func (f *authorityRelayFixture) call(method, path string, headers map[string]string, body any) (int, map[string]any) {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, f.url+path, bytes.NewReader(raw))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if f.host != "" {
		req.Header.Set(hostauth.Header, f.host)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	response, err := f.client.Do(req)
	if err != nil {
		f.t.Fatalf("fixture HTTP %s %s failed: %v", method, path, err)
	}
	defer func() { _ = response.Body.Close() }()
	var result map[string]any
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		f.t.Fatalf("fixture HTTP %s %s returned no JSON: %v", method, path, err)
	}
	return response.StatusCode, result
}

func requireRelayAuthorityRefusal(t *testing.T, status int, out map[string]any) {
	t.Helper()
	hint, _ := out["hint"].(string)
	if status != http.StatusForbidden || out["code"] != "E_HUMAN_AUTHORITY" || hint == "" {
		t.Errorf("protected relay refusal missing: HTTP%d code=%v hint=%q", status, out["code"], hint)
	}
	if out["session"] != nil || out["token"] != nil {
		t.Error("refused relay received legacy authority")
	}
}

func TestHumanAuthorityProtectedRelayRoutesRefuseUnknownAuthority(t *testing.T) {
	for _, joined := range []bool{false, true} {
		name := "legacy"
		if joined {
			name = "joined"
		}
		t.Run(name, func(t *testing.T) {
			f := newAuthorityRelayFixture(t, joined)
			paths := []string{"challenge", "session", "stream", "answer", "delivery"}
			if joined {
				paths = append(paths, "host-enroll")
			} else {
				paths = append(paths, "enroll")
			}
			for _, path := range paths {
				t.Run(path, func(t *testing.T) {
					method := http.MethodPost
					if path == "stream" {
						method = http.MethodGet
					}
					before := authorityContractFiles(t, f.dir)
					// No session, key, password or well-shaped enrollment body.
					// The policy must refuse before the legacy handler's checks.
					status, out := f.call(method, humanPrefix+path, nil, map[string]any{})
					requireRelayAuthorityRefusal(t, status, out)
					if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
						t.Error("protected route changed authority files")
					}
				})
			}
		})
	}
}

func TestHumanAuthorityProtectedRelayEnrollmentLeavesFilesUnchanged(t *testing.T) {
	for _, joined := range []bool{false, true} {
		name := "legacy"
		if joined {
			name = "joined"
		}
		t.Run(name, func(t *testing.T) {
			f := newAuthorityRelayFixture(t, joined)
			_, pub := authorityRelayKey(t) // different valid key, so old admission would write
			path := "/api/human/enroll"
			headers := map[string]string{"X-Dibs-Local": f.secret, "X-Dibs-Admin": "correct horse"}
			if joined {
				path = "/api/human/host-enroll"
				headers = nil
			}
			before := authorityContractFiles(t, f.dir)
			status, out := f.call(http.MethodPost, path, headers, map[string]any{"public_key": pub, "label": "new fixture key"})
			requireRelayAuthorityRefusal(t, status, out)
			if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
				t.Error("protected enrollment changed an authority file")
			}
		})
	}
}

func TestHumanAuthorityProtectedRelayRefusesBeforeKeyRead(t *testing.T) {
	for _, joined := range []bool{false, true} {
		name, file := "legacy", humankey.FileName
		if joined {
			name, file = "joined", humankey.HostFileName
		}
		t.Run(name, func(t *testing.T) {
			f := newAuthorityRelayFixture(t, joined)
			if err := os.WriteFile(filepath.Join(f.dir, file), []byte("not-json"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := authorityContractFiles(t, f.dir)
			status, out := f.call(http.MethodPost, "/api/human/challenge", nil, map[string]any{"key": f.key.ID})
			requireRelayAuthorityRefusal(t, status, out)
			if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
				t.Error("protected challenge changed an authority file")
			}
		})
	}
}

func TestHumanAuthorityProtectedRelayRefusesBeforePasswordRead(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	// The setup verified the real password first. Poison its backing store:
	// moving admission after checkAdmin would now return a legacy auth error.
	if err := os.WriteFile(filepath.Join(f.dir, "admin.hash"), []byte("not-a-password-hash"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := authorityContractFiles(t, f.dir)
	status, out := f.call(http.MethodPost, "/api/human/enroll",
		map[string]string{"X-Dibs-Local": f.secret, "X-Dibs-Admin": "correct horse"},
		map[string]any{"public_key": f.pub, "label": "fixture"})
	requireRelayAuthorityRefusal(t, status, out)
	if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
		t.Error("protected enrollment changed an authority file")
	}
}

func TestHumanAuthorityProtectedRelayDoesNotSpendNonce(t *testing.T) {
	for _, joined := range []bool{false, true} {
		name := "legacy"
		if joined {
			name = "joined"
		}
		t.Run(name, func(t *testing.T) {
			f := newAuthorityRelayFixture(t, joined)
			nonce, err := f.api.ledger.Challenge(f.key.Authority(), f.now)
			if err != nil || nonce == "" {
				t.Fatal("fixture nonce was not issued")
			}
			status, out := f.call(http.MethodPost, "/api/human/session", nil,
				map[string]any{"key": f.key.ID, "nonce": nonce, "signature": "invalid-fixture-signature"})
			requireRelayAuthorityRefusal(t, status, out)
			if !f.api.ledger.Redeem(f.key.Authority(), nonce, f.now) {
				t.Error("protected session request already spent the fixture nonce")
			}
		})
	}
}

func TestHumanAuthorityProtectedRelayDoesNotRevokeLegacySession(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	session, err := f.api.ledger.Open(f.key.Authority(), f.now)
	if err != nil || session == "" {
		t.Fatal("fixture session was not opened")
	}
	if removed, err := f.api.keys.Remove(f.key.ID); err != nil || !removed {
		t.Fatalf("fixture legacy key was not removed: removed=%v error=%v", removed, err)
	}
	if authority, ok := f.api.ledger.Session(session, f.now); !ok || authority != f.key.Authority() {
		t.Fatal("fixture session was not valid before the request")
	}
	before := authorityContractFiles(t, f.dir)
	status, out := f.call(http.MethodPost, "/api/human/answer", map[string]string{"Authorization": "Bearer " + session},
		map[string]any{"serial": 1, "disposition": "approve"})
	requireRelayAuthorityRefusal(t, status, out)
	if _, ok := f.api.ledger.Session(session, f.now); !ok {
		t.Error("protected refusal revoked a pre-existing legacy session before admission")
	}
	if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
		t.Error("protected answer changed an authority file")
	}
}
