// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/serviceauth"
)

func TestServiceCLIRequiresExplicitPagingGrantAtEachMint(t *testing.T) {
	for _, action := range []string{"add", "remint"} {
		for _, granted := range []bool{false, true} {
			args := []string{"job", "--to", "recipient-a", "--to", "recipient-b"}
			if granted {
				args = append(args, "--may-alert-human")
			}
			out := map[string]any{}
			if err := serviceIssueArguments(args, action, out); err != nil {
				t.Fatal(err)
			}
			actual, _ := out["may_alert_human"].(bool)
			if actual != granted || !reflect.DeepEqual(out["recipients"], []string{"recipient-a", "recipient-b"}) {
				t.Fatal("CLI lost the recipient or explicit paging grant")
			}
		}
	}
	if err := serviceIssueArguments([]string{"job", "--to", "--may-alert-human"}, "add", map[string]any{}); err == nil {
		t.Fatal("CLI accepted a flag as a recipient")
	}
}

func TestServiceProfileReloadsCredentialAndNeverFallsBack(t *testing.T) {
	dir := cliIPCProfile(t)
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte("legacy-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, digit := range []string{"a", "b"} {
		key := serviceauth.Prefix + strings.Repeat(digit, 64)
		if err := importServiceCredential(dir, strings.NewReader(key)); err != nil {
			t.Fatal(err)
		}
		if marker, err := coordinationCredentialIn(dir); err != nil || marker != "service-sender-profile" {
			t.Fatal("no service mode", err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://example.test/mcp", nil)
		req.Header.Set("X-Dibs-Local", "marker")
		if err := refreshCoordinationCredential(req, dir); err != nil || req.Header.Get(serviceauth.Header) != key || req.Header.Get("X-Dibs-Local") != "" {
			t.Fatal("did not reload service-only credential", err)
		}
	}
	if err := os.Remove(filepath.Join(dir, serviceauth.File)); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinationCredentialIn(dir); err == nil {
		t.Fatal("missing service key fell back to local secret")
	}
}

func TestServiceSendCLIUsesRealMCPAndReturnsStaleGrantFailure(t *testing.T) {
	dir := cliIPCProfile(t)
	data := t.TempDir()
	box, err := ledger.LoadOrCreateKey(filepath.Join(data, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(data, "ledger.jsonl"), "service-cli", box)
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(core.NewState("service-cli", core.DefaultLimits()), led, nil)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; _ = led.Close() })
	for _, name := range []string{"admin", "recipient"} {
		if _, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := eng.GrantRole(ctx, "admin", core.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	minted, err := eng.ServiceSendersByHuman(ctx, "add", "", "job", []string{"recipient"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := importServiceCredential(dir, strings.NewReader(minted["credential"].(string))); err != nil {
		t.Fatal(err)
	}
	server := mcp.New(eng)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Dibs-Local") != "" || r.Header.Get("Authorization") != "" {
			t.Error("CLI mixed service and ordinary authority")
		}
		scoped, err := eng.AuthenticateService(r.Context(), r.Header.Get(serviceauth.Header))
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(err)
			return
		}
		server.ServeHTTP(w, r.WithContext(scoped))
	}))
	t.Cleanup(srv.Close)
	trustDiagnosticServer(t, dir, srv)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", srv.URL)
	t.Setenv("DIBS_TRANSPORT", "https")
	t.Setenv("DIBS_TOKEN", "")
	t.Setenv("DIBS_INVITE", "")
	reresolveMCPEndpoint()
	t.Cleanup(reresolveMCPEndpoint)
	if err := sendCmd([]string{"--to", "recipient", "--op-id", "event", "allowed service mail"}); err != nil {
		t.Fatal("positive CLI control failed", err)
	}
	if _, err := eng.Do(ctx, &core.Op{Kind: core.OpPrune, To: "recipient"}); err != nil {
		t.Fatal("setup prune", err)
	}
	err = sendCmd([]string{"--to", "recipient", "stale service mail"})
	var domain *core.Error
	if !errors.As(err, &domain) || domain.Code != "E_SERVICE_RECIPIENT_CHANGED" || !strings.Contains(domain.Hint, "re-mint") {
		t.Fatalf("CLI did not return non-success and actionable stale-grant error: %v", err)
	}
	if err := sendCmd([]string{"--to", "recipient", "--type", "request", "not permitted"}); err == nil {
		t.Fatal("service CLI accepted request")
	}
}
