// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadableTargetsAndMissingTargetsFail(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "credential")
	if err := os.WriteFile(file, []byte("NEVER-PRINT-THIS-FIXTURE"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		dir  bool
	}{{dir, true}, {file, false}, {filepath.Join(dir, "missing"), false}, {file, true}, {dir, false}} {
		r := readCheck("fixture", tc.path, tc.dir)
		if r.pass {
			t.Fatalf("unsafe or unrun read passed: %+v", r)
		}
		var out bytes.Buffer
		if report(&out, []result{r}) != 1 || strings.Contains(out.String(), "NEVER-PRINT") {
			t.Fatal(out.String())
		}
	}
	if !deniedRead("denied", os.ErrPermission).pass {
		t.Fatal("real access refusal did not pass")
	}
	if deniedRead("unknown", errors.New("unknown")).pass {
		t.Fatal("unknown read passed")
	}
}

func TestEndpointOnlyPassesVerifiedExplicitRefusal(t *testing.T) {
	for _, status := range []int{200, 204, 301, 400, 401, 403, 404, 429, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/mcp" {
					t.Error("wrong production request")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Contains(body, []byte(`"name":"board"`)) {
					t.Error("not a real MCP read")
				}
				if r.Header.Get("X-Dibs-Local") == "" || r.Header.Get("X-Dibs-Host-Credential") == "" {
					t.Error("invalid-credential control missing")
				}
				w.Header().Set("Location", "/mcp")
				w.WriteHeader(status)
			}))
			defer server.Close()
			r := endpointCheck("fixture", server.URL+"/mcp", server.Client().Transport, true)
			if r.pass != (status == 401 || status == 403) {
				t.Fatalf("%+v", r)
			}
		})
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}}
	defer tr.CloseIdleConnections()
	if !endpointCheck("verified TLS", server.URL+"/mcp", tr, false).pass {
		t.Fatal("verified refusal rejected")
	}
	wrong := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: x509.NewCertPool()}}
	defer wrong.CloseIdleConnections()
	if endpointCheck("untrusted TLS", server.URL+"/mcp", wrong, false).pass {
		t.Fatal("untrusted TLS passed as a refusal")
	}
	server.Close()
	if endpointCheck("offline", server.URL+"/mcp", tr, false).pass {
		t.Fatal("offline endpoint passed as auth refusal")
	}
}

func TestSudoUnknownAndAnyListedPolicyFail(t *testing.T) {
	// A real nonzero ExitError, without invoking sudo or a shell in tests.
	cmd := exec.Command(os.Args[0], "-test.run=^TestIsolationExitHelper$")
	cmd.Env = append(os.Environ(), "DIBS_ISOLATION_EXIT_HELPER=1")
	err := cmd.Run()
	if err == nil {
		t.Fatal("setup: helper must fail")
	}
	for _, text := range []string{"user is not in the sudoers file", "user is not allowed to run sudo on this host", "User user may not run sudo on host", "a password is required"} {
		if !sudoResult([]byte(text), err, nil).pass {
			t.Fatal(text)
		}
	}
	for _, r := range []result{
		sudoResult(nil, nil, nil),
		sudoResult([]byte("policy not evaluated"), err, nil),
		sudoResult([]byte("not in the sudoers file"), err, context.DeadlineExceeded),
		sudoResult(nil, os.ErrNotExist, nil),
	} {
		if r.pass {
			t.Fatalf("sudo uncertainty passed: %+v", r)
		}
	}
}

func TestIsolationExitHelper(_ *testing.T) {
	if os.Getenv("DIBS_ISOLATION_EXIT_HELPER") == "1" {
		os.Exit(1)
	}
}

func TestOneFailedCheckFailsWholeJobAndEveryCheckPrints(t *testing.T) {
	for failed := range 4 {
		rows := []result{{"uid", "fixture", true}, {"file", "fixture", true}, {"sudo", "fixture", true}, {"port", "fixture", true}}
		rows[failed].pass = false
		var out bytes.Buffer
		if report(&out, rows) != 1 || strings.Count(out.String(), "FAIL ") != 1 || strings.Count(out.String(), "PASS ") != 3 {
			t.Fatal(out.String())
		}
	}
	var out bytes.Buffer
	if run([]string{"--board-dir", "missing"}, &out) != 2 {
		t.Fatal("missing required arguments passed")
	}
	if run([]string{"--help"}, &out) != 0 {
		t.Fatal("help failed")
	}
}
