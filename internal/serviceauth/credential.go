// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package serviceauth defines a service-only bearer, distinct from host access.
package serviceauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Header and prefix keep service credentials disjoint from other principals.
const (
	Header = "X-Dibs-Service-Credential"
	Prefix = "dibs_service_v1_"
	File   = "service.credential"
)

// New follows the existing host credential's opaque-bearer/verifier pattern,
// with a distinct wire prefix. No expiry is implied by this credential format.
func New() (credential, verifier string, err error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", "", err
	}
	credential = Prefix + hex.EncodeToString(entropy[:])
	verifier, _ = Verifier(credential)
	return credential, verifier, nil
}

// Verifier validates the dedicated credential format and computes its verifier.
func Verifier(credential string) (string, bool) {
	encoded, ok := strings.CutPrefix(credential, Prefix)
	if !ok || len(encoded) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(encoded); err != nil {
		return "", false
	}
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:]), true
}
