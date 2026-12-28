// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Enter the real protected gate/mux, not the formatter alone. A refusal must
// still be an HTTP error, never a successful event stream carrying an error.
func TestHumanAuthorityRelayStreamRefusesBeforeStreamHeaders(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+"/api/human/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("refusal is not JSON: %s %v", body, err)
	}
	requireRelayAuthorityRefusal(t, response.StatusCode, out)
	if strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") ||
		strings.Contains(string(body), ": attached") || strings.Contains(string(body), "data:") {
		t.Fatal("refusal began an event stream")
	}
	if f.eng.HumanRelays() != 0 || f.eng.HumanIdentity() != "" {
		t.Fatal("refused stream installed a subscription or minted a human")
	}
}

// This separately checks the encoder used for an attachment error. The real
// immutable protected fixture is already refused at the stream's first gate.
func TestHumanAuthorityRelayAttachmentErrorEncoding(t *testing.T) {
	w := httptest.NewRecorder()
	err := &core.Error{Code: "E_HUMAN_AUTHORITY", Msg: "fixture refusal", Hint: "fixture corrective action"}
	if humanAuthorityResult(w, err) {
		t.Fatal("error encoder admitted an attachment error")
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	requireRelayAuthorityRefusal(t, w.Code, out)
	if out["hint"] != "fixture corrective action" || strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatal("attachment refusal lost its hint or began a stream")
	}
}
