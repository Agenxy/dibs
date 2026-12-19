// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package serviceauth

import (
	"testing"

	"github.com/agenxy/dibs/internal/hostauth"
)

func TestServiceCredentialNeverAuthenticatesAsAHost(t *testing.T) {
	service, verifier, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := Verifier(service); !ok || got != verifier {
		t.Fatal("minted service credential does not reproduce its verifier")
	}
	if _, ok := hostauth.Verifier(service); ok {
		t.Fatal("service credential accepted as host enrollment authority")
	}
	host, _, err := hostauth.New()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := Verifier(host); ok {
		t.Fatal("host credential accepted as a service credential")
	}
	for _, malformed := range []string{"", Prefix, Prefix + "not-hex"} {
		if _, ok := Verifier(malformed); ok {
			t.Fatal("malformed service credential accepted")
		}
	}
}
