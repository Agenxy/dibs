// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
)

// Enter the production HTTP gate/mux with no native peer evidence. Protected
// policy must refuse before the legacy handler's transport/body checks. This
// control does not qualify a kernel audit token, code identity, independent
// helper enrollment, or the valid-peer path; those need separate controls.
func TestHumanAuthorityProtectedNativeHTTPRejectsLegacyEntry(t *testing.T) {
	f := newAuthorityRelayFixture(t, false)
	gate := newAuthGate(f.secret, filepath.Join(f.dir, "admin.hash"), "127.0.0.1:4777")
	mux := http.NewServeMux()
	native := registerNativeHumanAPI(mux, f.eng, f.api)
	native.verify = func(context.Context, []byte) error {
		t.Error("unknown HTTP fixture unexpectedly reached native peer verification")
		return errors.New("fixture has no installed native peer")
	}
	server := httptest.NewTLSServer(gate.wrap(mux))
	t.Cleanup(server.Close)
	f.url, f.client = server.URL, server.Client()
	if f.eng.HumanIdentity() != "" {
		t.Fatal("fixture already has an acting human identity")
	}
	for _, path := range []string{"message", "answer", "media", "upload", "devices", "devices/list", "devices/revoke"} {
		t.Run(path, func(t *testing.T) {
			before := authorityContractFiles(t, f.dir)
			status, out := f.call(http.MethodPost, "/api/human/native/"+path, nil,
				map[string]any{"node": f.eng.NodeID(), "serial": 1})
			requireRelayAuthorityRefusal(t, status, out)
			if !reflect.DeepEqual(before, authorityContractFiles(t, f.dir)) {
				t.Error("refused native HTTP request changed authority files")
			}
			if f.eng.HumanIdentity() != "" {
				t.Error("refused native HTTP request created a human identity")
			}
		})
	}
}
