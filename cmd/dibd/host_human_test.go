// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/humankey"
)

type noHubHumanScreen struct{ t *testing.T }

func (noHubHumanScreen) Available() bool { return false }
func (n noHubHumanScreen) Ask(humanask.Message) (humanask.Answer, error) {
	n.t.Error("hub used a notifier that cannot post")
	return humanask.Answer{}, nil
}

func joinedHumanHarness(t *testing.T, screens ...engine.HumanNotifier) *relayHarness {
	t.Helper()
	var screen engine.HumanNotifier = noHubHumanScreen{t: t}
	if len(screens) > 0 {
		screen = screens[0]
	}
	e, _ := testEngine(t, screen)
	return joinedHumanHarnessOnEngine(t, e)
}

func joinedHumanHarnessOnEngine(t *testing.T, e *engine.Engine) *relayHarness {
	t.Helper()
	dir := t.TempDir()
	g := newAuthGate("board-secret", filepath.Join(dir, "admin.hash"), "127.0.0.1:4777")
	g.hostCredentials = e
	mux := http.NewServeMux()
	registerHumanAPI(mux, e, g, dir)
	srv := httptest.NewTLSServer(g.wrap(mux))
	t.Cleanup(srv.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	added, err := e.HostCredentialByHuman(t.Context(), "add", "human-laptop", "human-laptop")
	if err != nil {
		t.Fatal(err)
	}
	return &relayHarness{t: t, eng: e, srv: srv, priv: key, pub: base64.StdEncoding.EncodeToString(der), host: added["credential"].(string)}
}

func enrollHostHuman(t *testing.T, h *relayHarness) {
	t.Helper()
	code, out := h.post("/api/human/host-enroll", nil, map[string]string{"public_key": h.pub, "host_id": "not-the-authenticated-host"})
	if code != http.StatusOK {
		t.Fatalf("host auto-enrollment: HTTP%d %v", code, out)
	}
	h.key = out["key"].(string)
}

// Actual HTTPS gate + enrolled host principal + human API + writer, with no
// admin password, native window or presence helper. The UI choice itself is
// simulated; every signature below is real standard-library P-256.
func TestJoinedHostHumanNoticePendingThenSignedAnswer(t *testing.T) {
	h := joinedHumanHarness(t)
	serial := h.agentSends("late-presenter", core.Op{MsgType: core.MsgNotify, Body: "pending urgent notice", RequestPriority: "high"})
	pending, err := h.eng.PendingForHuman(t.Context())
	if err != nil || len(pending) != 1 || pending[0].Serial != serial {
		t.Fatalf("notice was lost without presenter: %+v %v", pending, err)
	}
	enrollHostHuman(t, h)
	session := h.session()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := h.attach(ctx, session)
	if n := next(t, feed); n.Serial != serial {
		t.Fatalf("late presenter got wrong notice: %+v", n)
	}
	code, out := h.post("/api/human/delivery", map[string]string{"Authorization": "Bearer " + session}, map[string]any{"serial": serial, "state": "posted"})
	if code != http.StatusOK {
		t.Fatalf("receipt: HTTP%d %v", code, out)
	}
	pending, err = h.eng.PendingForHuman(t.Context())
	if err != nil || len(pending) != 0 {
		t.Fatalf("posted notice would be presented twice: %+v %v", pending, err)
	}

	grant := h.agentSends("grant-requester", core.Op{MsgType: core.MsgRequest, Body: "make coordinator", Grant: "coordinator"})
	if n := next(t, feed); n.Serial != grant || n.Grant != "coordinator" {
		t.Fatalf("grant notice: %+v", n)
	}
	hdr := map[string]string{"Authorization": "Bearer " + session}
	code, _ = h.post("/api/human/answer", hdr, map[string]any{"serial": grant, "disposition": "approve"})
	if code != http.StatusUnauthorized {
		t.Fatalf("grant without signature: HTTP%d", code)
	}
	nonce, node := h.challenge()
	approval := map[string]any{"serial": grant, "disposition": "approve", "nonce": nonce, "signature": h.sign(humankey.AnswerMessage(node, grant, "approve", nonce))}
	code, out = h.post("/api/human/answer", hdr, approval)
	if code != http.StatusOK || stateOf(t, h.eng, grant) != "closed" {
		t.Fatalf("signed host approval: HTTP%d %v", code, out)
	}
	code, _ = h.post("/api/human/answer", hdr, approval)
	if code != http.StatusConflict {
		t.Fatalf("first-answer-wins lost: HTTP%d", code)
	}
}

func TestJoinedHumanAuthorityCannotOutliveOrCrossHostIssuance(t *testing.T) {
	h := joinedHumanHarness(t)
	enrollHostHuman(t, h)
	session := h.session()
	nonce, node := h.challenge()
	streamCtx, stopStream := context.WithCancel(t.Context())
	defer stopStream()
	h.attach(streamCtx, session)
	if h.eng.HumanRelays() != 1 {
		t.Fatal("setup: live human stream did not attach")
	}
	oldSession := map[string]string{"Authorization": "Bearer " + session}
	other, err := h.eng.HostCredentialByHuman(t.Context(), "add", "other-laptop", "other-laptop")
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"", other["credential"].(string)} {
		code, _ := h.post("/api/human/challenge", map[string]string{"X-Dibs-Host-Credential": host}, map[string]string{"key": h.key})
		if code != http.StatusUnauthorized {
			t.Fatalf("foreign/no host used bound key: HTTP%d", code)
		}
		code, _ = h.post("/api/human/delivery", map[string]string{"X-Dibs-Host-Credential": host, "Authorization": "Bearer " + session}, map[string]any{"serial": 1, "state": "posted"})
		if code != http.StatusUnauthorized {
			t.Fatalf("foreign/no host used session: HTTP%d", code)
		}
	}
	if _, err = h.eng.HostCredentialByHuman(t.Context(), "revoke", "human-laptop", ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for h.eng.HumanRelays() != 0 {
		select {
		case <-deadline.C:
			t.Fatal("revoking the host did not detach its live human stream")
		case <-tick.C:
		}
	}
	code, _ := h.post("/api/human/challenge", nil, map[string]string{"key": h.key})
	if code != http.StatusUnauthorized {
		t.Fatalf("revoked host admitted: HTTP%d", code)
	}
	added, err := h.eng.HostCredentialByHuman(t.Context(), "add", "human-laptop", "human-laptop")
	if err != nil {
		t.Fatal(err)
	}
	h.host = added["credential"].(string)
	enrollHostHuman(t, h) // same device public key, new issuance, no human prompt
	code, _ = h.post("/api/human/delivery", oldSession, map[string]any{"serial": 1, "state": "posted"})
	if code != http.StatusUnauthorized {
		t.Fatalf("old session revived under fresh credential: HTTP%d", code)
	}
	code, _ = h.post("/api/human/session", nil, map[string]string{"key": h.key, "nonce": nonce, "signature": h.sign(humankey.SessionMessage(node, nonce))})
	if code != http.StatusUnauthorized {
		t.Fatalf("old challenge revived under fresh issuance: HTTP%d", code)
	}
	if got := h.session(); got == "" || got == session {
		t.Fatal("renewed host could not start a fresh session")
	}
}

func TestAutoHumanEnrollmentRefusesCoordinationAndAgentCredentials(t *testing.T) {
	h := joinedHumanHarness(t)
	for _, headers := range []map[string]string{
		{"X-Dibs-Host-Credential": ""},
		{"X-Dibs-Host-Credential": "", "X-Dibs-Local": "board-secret"},
		{"X-Dibs-Host-Credential": "", "Authorization": "Bearer agent-token"},
	} {
		code, _ := h.post("/api/human/host-enroll", headers, map[string]string{"public_key": h.pub})
		if code != http.StatusUnauthorized {
			t.Fatalf("unjoined enrollment: HTTP%d", code)
		}
	}
}
