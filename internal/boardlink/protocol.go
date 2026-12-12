// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package boardlink carries standalone board-to-board credentials and requests.
package boardlink

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
)

// Link protocol header and route names. TLS proves the peer identity.
const (
	Header            = "X-Dibs-Link"
	EnrollPath        = "/v1/enroll"
	HiveOfferPath     = "/v1/hive/offer"
	HiveReceiptPath   = "/v1/hive/receipt"
	DirectoryPath     = "/v1/directory"
	ReadyPath         = "/v1/ready"
	DeliverPath       = "/v1/deliver"
	ContactRetryQuery = "retry=contact"
	codePrefix        = "dibs-link-v1."
)

// Diagnostic states describe the observed TLS path, independently of mail.
const (
	PinnedTLS  = "pinned_tls"
	WrongKey   = "wrong_key"
	DialFailed = "dial_failed"
	TLSFailed  = "tls_failed"
)

// Diagnostic is one active link's reachability in the private admin response.
type Diagnostic struct {
	Alias  string `json:"alias"`
	Remote string `json:"remote"`
	State  string `json:"state"`
}

// Diagnostics is the result of the read-only link doctor check.
type Diagnostics struct {
	Links           []Diagnostic `json:"links"`
	ListenerEnabled bool         `json:"listener_enabled"`
}

// Invitation is the authority and one-use proof passed between operators.
type Invitation struct {
	ID    string `json:"id"`
	Addr  string `json:"addr"`
	Pin   string `json:"pin"`
	Proof string `json:"proof"`
}

// Enrollment sends the proof only after pinning the server certificate.
type Enrollment struct {
	ID    string `json:"id"`
	Proof string `json:"proof"`
}

// NewInvitation generates independent public generation and private proof.
func NewInvitation(addr, pin string) Invitation {
	var id [16]byte
	var proof [32]byte
	// On supported Go versions rand.Read fills the entire buffer or fails closed.
	_, _ = rand.Read(id[:])
	_, _ = rand.Read(proof[:])
	return Invitation{ID: hex.EncodeToString(id[:]), Addr: addr, Pin: pin, Proof: hex.EncodeToString(proof[:])}
}

// Code serializes the invitation for transport out of band.
func (i Invitation) Code() string {
	wire, _ := json.Marshal(i)
	return codePrefix + base64.RawURLEncoding.EncodeToString(wire)
}

// DecodeInvitation reads one supported code without ever echoing its proof.
func DecodeInvitation(code string) (Invitation, error) {
	var i Invitation
	encoded, ok := strings.CutPrefix(strings.TrimSpace(code), codePrefix)
	if ok && len(encoded) < 1024 {
		wire, err := base64.RawURLEncoding.DecodeString(encoded)
		if err == nil && json.Unmarshal(wire, &i) == nil && validHex(i.ID, 16) &&
			validHex(i.Pin, 32) && validHex(i.Proof, 32) && ValidAuthority(i.Addr) {
			return i, nil
		}
	}
	return Invitation{}, errors.New("invalid board-link code; use the whole code from dibs link create")
}

// ProofVerifier keeps the one-use secret out of the encrypted ledger too.
func ProofVerifier(proof string) string {
	if !validHex(proof, 32) {
		return ""
	}
	digest := sha256.Sum256([]byte("dibs-link-proof-v1\x00" + proof))
	return hex.EncodeToString(digest[:])
}

func validHex(v string, size int) bool {
	if len(v) != 2*size {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// ValidAuthority accepts only host:port for a direct connection or TCP relay.
func ValidAuthority(addr string) bool {
	if len(addr) > 255 || strings.ContainsAny(addr, "/\\?#@%\t\r\n ") {
		return false
	}
	host, port, err := net.SplitHostPort(addr)
	p, portErr := strconv.Atoi(port)
	return err == nil && host != "" && portErr == nil && p > 0 && p <= 65535 && strconv.Itoa(p) == port
}
