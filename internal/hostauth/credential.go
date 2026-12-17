// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package hostauth defines the joined-machine credential and identity formats.
package hostauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	// Header carries the credential from the joining profile over HTTPS.
	Header = "X-Dibs-Host-Credential"
	// Prefix identifies the versioned opaque credential format.
	Prefix = "dibs_host_v1_"
	// File is the name of the private credential in the join profile.
	File = "host.credential"
	// IdentityPath returns the joined host authenticated by Header over HTTPS.
	IdentityPath = "/api/host-identity"
)

// Identity is the authenticated joined host's response to GET IdentityPath.
type Identity struct {
	HostID string `json:"host_id"`
	NodeID string `json:"node_id"`
}

// New mints a credential. The caller persists only its verifier.
func New() (credential, verifier string, err error) {
	var entropy [32]byte
	if _, err = rand.Read(entropy[:]); err != nil {
		return "", "", err
	}
	credential = Prefix + hex.EncodeToString(entropy[:])
	verifier, _ = Verifier(credential)
	return credential, verifier, nil
}

// Verifier returns a hash only for a credential of the expected wire shape.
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
