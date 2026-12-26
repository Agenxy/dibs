// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// Capture today's actual HTTP gate/API/writer behavior BEFORE B moves checks.
// No protected test switch exists here yet. These tests must still pass after
// wiring, with identical error/hint text. They are compatibility, not isolation
// proof or native qualification. All credentials and stores are fixture-only.
func TestHumanAuthorityOffRelayContract(t *testing.T) {
	for _, mode := range []string{"legacy", "joined"} {
		t.Run(mode, func(t *testing.T) {
			isolateAuthorityContractHome(t)
			var h *relayHarness
			if mode == "joined" {
				h = joinedHumanHarness(t)
				enrollHostHuman(t, h)
			} else {
				h = newRelayHarness(t, noHubHumanScreen{t: t})
				h.enroll()
			}
			session := h.session()
			serial := h.agentSends("off-contract-requester", core.Op{
				MsgType: core.MsgRequest, Body: "Fixture request without a privilege grant",
			})
			answer := map[string]any{"serial": serial, "disposition": "approve"}
			before := authorityContractFiles(t, h.dir)
			code, out := h.post("/api/human/answer", nil, answer)
			requireAuthorityContractError(t, code, out, http.StatusUnauthorized, "no relay session",
				"open one: POST /api/human/challenge, sign it, POST /api/human/session")
			if !reflect.DeepEqual(before, authorityContractFiles(t, h.dir)) {
				t.Fatal("missing-session refusal changed authority store files")
			}
			headers := map[string]string{"Authorization": "Bearer " + session}
			code, out = h.post("/api/human/answer", headers, answer)
			if code != http.StatusOK || out["ok"] != true || stateOf(t, h.eng, serial) != "closed" {
				t.Fatalf("ordinary fixture answer changed: HTTP %d, error=%v", code, out["error"])
			}
			before = authorityContractFiles(t, h.dir)
			code, out = h.post("/api/human/answer", headers, answer)
			requireAuthorityContractError(t, code, out, http.StatusConflict, "already answered",
				"somebody answered it first, on the board or on another relay")
			if !reflect.DeepEqual(before, authorityContractFiles(t, h.dir)) {
				t.Fatal("settled-answer refusal changed authority store files")
			}
		})
	}
}

func TestHumanAuthorityOffNativeHTTPRefusalContract(t *testing.T) {
	isolateAuthorityContractHome(t)
	eng, _ := testEngine(t, noHubHumanScreen{t: t})
	dir := t.TempDir()
	gate := newAuthGate("fixture-only-secret", filepath.Join(dir, "admin.hash"), "127.0.0.1:4777")
	mux := http.NewServeMux()
	human := registerHumanAPI(mux, eng, gate, dir)
	registerNativeHumanAPI(mux, eng, human)
	server := httptest.NewServer(gate.wrap(mux))
	t.Cleanup(server.Close)
	h := &relayHarness{t: t, eng: eng, url: server.URL, client: server.Client(), dir: dir}
	for _, path := range []string{"message", "answer", "media", "upload", "devices", "devices/list", "devices/revoke"} {
		t.Run(path, func(t *testing.T) {
			before := authorityContractFiles(t, dir)
			code, out := h.post("/api/human/native/"+path, nil, map[string]any{})
			requireAuthorityContractError(t, code, out, http.StatusUnauthorized,
				"no native peer audit token", "open this notification with the installed Dibs app or use the board")
			if !reflect.DeepEqual(before, authorityContractFiles(t, dir)) {
				t.Fatal("unattested HTTP refusal changed authority store files")
			}
		})
	}
}

func TestHumanAuthorityOffBoardActionContract(t *testing.T) {
	isolateAuthorityContractHome(t)
	// This fixture obtains its cookie/page key through actual password
	// bootstrap and redemption, then uses the real web mux and writer.
	f := newBoardMediaFixture(t, noHubHumanScreen{t: t})
	const locked = "unauthorized: coordination needs the local secret (X-Dibs-Local); the board needs a " +
		"session from `dibs web`, which unlocks with Touch ID where there is a sensor " +
		"and an admin password where there is not\n"
	serial, _ := f.mail([]byte("fixture question"), "text/plain")
	body, err := json.Marshal(map[string]any{"serial": serial, "body": "fixture answer"})
	if err != nil {
		t.Fatal(err)
	}
	for _, authority := range []string{"secret", "cookie"} {
		w := f.call(http.MethodPost, "/api/act/respond", body, authority, nil)
		if w.Code != http.StatusUnauthorized || w.Body.String() != locked {
			t.Fatalf("OFF board refusal changed for %s: HTTP%d %q", authority, w.Code, w.Body.String())
		}
		if stateOf(t, f.eng, serial) != "open" {
			t.Fatal("board refusal answered the fixture question")
		}
	}
	w := f.call(http.MethodPost, "/api/act/respond", body, "page", nil)
	if w.Code != http.StatusOK || f.json(w)["error"] != nil || stateOf(t, f.eng, serial) != "closed" {
		t.Fatalf("OFF authenticated board answer changed: HTTP%d", w.Code)
	}
}

func requireAuthorityContractError(t *testing.T, code int, out map[string]any, wantCode int, message, hint string) {
	t.Helper()
	if code != wantCode || out["error"] != message || out["hint"] != hint {
		t.Fatalf("OFF contract changed: HTTP %d error=%v hint=%v; want HTTP %d error=%q hint=%q",
			code, out["error"], out["hint"], wantCode, message, hint)
	}
}

func authorityContractFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected nested authority store %s", entry.Name())
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(body)
	}
	return files
}

func isolateAuthorityContractHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", filepath.Join(home, "fixture-profile"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("DIBS_NOTIFY", "")
}
