// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/hex"
	"strings"
	"time"
	"unicode"
)

// Host credential ledger operation names and the snapshot reader requirement.
const (
	OpHostCredentialAdd    = "host_credential_add"    // #nosec G101 -- ledger op name
	OpHostCredentialRevoke = "host_credential_revoke" // #nosec G101 -- ledger op name
	FeatureHostCredentials = "host-credentials/v1"
)

// HostCredential is the durable access configuration. An empty verifier
// represents a revoked issuance; its original generation remains visible.
type HostCredential struct {
	HostID     string `json:"host_id"`
	Label      string `json:"label,omitempty"`
	Verifier   string `json:"verifier,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
}

// HostPrincipal is the authority authenticated by the transport. Its generation
// prevents a request admitted under a revoked key from using a reissued key.
type HostPrincipal struct {
	HostID     string
	Generation uint64
}

// HostPrincipalActive reports whether this exact issuance is still current.
func (s *State) HostPrincipalActive(p HostPrincipal) bool {
	c, ok := s.HostCredentials[p.HostID]
	return ok && c.Verifier != "" && c.Generation == p.Generation
}

// HostScopeError gives the corrective action for an out-of-scope call.
func HostScopeError() error {
	return errf("E_HOST_SCOPE", "use the agent's enrolled host; ask the hub admin about enrollment or relocation",
		"the joined host cannot act for that identity")
}

// HostCredentialError refuses an inactive issuance without disclosing its history.
func HostCredentialError() error {
	return errf("E_HOST_CREDENTIAL", "ask the hub admin to check dibs host list; import a current credential",
		"host credential is unknown or revoked")
}

// ValidateHostPrincipal checks the issuance and, when supplied, the agent token.
func (s *State) ValidateHostPrincipal(p HostPrincipal, token string) error {
	if !s.HostPrincipalActive(p) {
		return HostCredentialError()
	}
	if token != "" {
		a := s.AgentByToken(token)
		if a == nil || !agentOnProvedHost(a, p.HostID) {
			return HostScopeError()
		}
	}
	return nil
}

func agentOnProvedHost(a *Agent, hostID string) bool {
	return a.Agent != nil && a.Agent.HostID == hostID
}

func (s *State) admitHostCredential(op *Op) error {
	if op.HostPrincipal != (HostPrincipal{}) {
		return s.admitHostOperation(op)
	}
	if op.Kind != OpHostCredentialAdd && op.Kind != OpHostCredentialRevoke {
		return nil
	}
	if !op.HostAdmin {
		if op.Token == "" {
			return errf("E_NOT_PERMITTED", "run dibs host add or revoke with hub admin authorization",
				"host credential operations require an admin")
		}
		if _, err := s.HostCredentialAdmin(op.Token); err != nil {
			return err
		}
	}
	c := op.HostCredential
	if c == nil || !validEnrollmentID(c.HostID) {
		return errf("E_HOST_ID", "use the host enrollment command printed by the joining machine", "invalid host ID")
	}
	current := s.HostCredentials[c.HostID]
	if op.Kind == OpHostCredentialRevoke {
		if current.Verifier == "" {
			return errf("E_HOST_CREDENTIAL", "run dibs host list to see active host IDs", "no active credential for this host")
		}
		return nil
	}
	return s.admitHostEnrollment(c, current)
}

// HostCredentialAdmin authenticates the current admin, including for list queries.
func (s *State) HostCredentialAdmin(token string) (*Agent, error) {
	a := s.AgentByToken(token)
	if a == nil || !a.IsAdmin() {
		return nil, ErrNotAdmin
	}
	return a, nil
}

func validEnrollmentID(id string) bool {
	return id != "" && len(id) <= 160 &&
		!strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func (s *State) admitHostEnrollment(c *HostCredential, current HostCredential) error {
	if c.HostID == s.NodeID || c.Label == "" || c.Label != strings.TrimSpace(c.Label) ||
		len(c.Label) > 160 || strings.ContainsFunc(c.Label, unicode.IsControl) {
		return errf("E_HOST_ID", "supply a nonempty label and the joining machine's HostID", "invalid host enrollment")
	}
	verifier, err := hex.DecodeString(c.Verifier)
	if err != nil || len(verifier) != 32 {
		return errf("E_HOST_CREDENTIAL", "use dibs host add to mint a new credential", "invalid host credential verifier")
	}
	if current.Verifier != "" {
		return errf("E_HOST_CREDENTIAL", "run dibs host list and revoke the active credential before reissuing",
			"this host already has an active credential")
	}
	for _, other := range s.HostCredentials {
		if constEq(other.Verifier, c.Verifier) {
			return errf("E_HOST_CREDENTIAL", "retry dibs host add to mint a distinct credential",
				"credential verifier is already in use")
		}
	}
	return nil
}

func (s *State) admitHostOperation(op *Op) error {
	p := op.HostPrincipal
	if err := s.ValidateHostPrincipal(p, op.Token); err != nil {
		return err
	}
	switch op.Kind {
	case OpHostCredentialAdd, OpHostCredentialRevoke:
		return HostScopeError()
	case OpRespond:
		if s.hostResponseGrantsAuthority(op) {
			return HostScopeError()
		}
	case OpRegister, OpResume, OpUpdate:
		if op.Agent != nil && op.Agent.HostID != "" && op.Agent.HostID != p.HostID {
			return HostScopeError()
		}
	}
	if op.Kind != OpRegister && op.Kind != OpResume && op.Kind != OpBindSession {
		return nil
	}
	return s.admitHostSessionBinding(op, p.HostID)
}

func (s *State) hostResponseGrantsAuthority(op *Op) bool {
	m := s.Messages[op.MsgSerial]
	return m != nil && (op.Disposition == "approve" || op.Disposition == "accept") &&
		(m.Grant != "" || m.Adopt != "" || m.Merge != nil)
}

func (s *State) admitHostSessionBinding(op *Op, hostID string) error {
	for _, nonce := range append([]string{op.Nonce, op.ParentNonce}, op.RecoveryNonces...) {
		if a := s.Agents[s.Nonces[nonce]]; a != nil && !agentOnProvedHost(a, hostID) {
			return HostScopeError()
		}
	}
	if op.Kind == OpRegister && op.Nonce == "" {
		if a := s.ReattachTarget(op); a != nil && !agentOnProvedHost(a, hostID) {
			return HostScopeError()
		}
	}
	// The historical fold can move an unstamped session binding. Admission
	// treats an unknown host as outside a proved host's authority.
	if s.hostlessSessionCollision(op.SessionID) || s.hostlessSessionCollision(op.SessionAlias) {
		return HostScopeError()
	}
	return nil
}

func (s *State) hostlessSessionCollision(session string) bool {
	if session == "" {
		return false
	}
	for _, a := range s.Agents {
		if (a.Agent == nil || a.Agent.HostID == "") && a.holdsSession(session) {
			return true
		}
	}
	return false
}

func (s *State) applyHostCredential(op *Op, now time.Time) (Result, []Event, error) {
	if op.HostCredential == nil {
		return nil, nil, errf("E_LEDGER_OP", "verify the ledger from a known-good backup",
			"host credential operation has no record")
	}
	c := *op.HostCredential
	event := "host.credential_added"
	if op.Kind == OpHostCredentialRevoke {
		c = s.HostCredentials[c.HostID]
		c.Verifier = ""
		event = "host.credential_revoked"
	} else {
		c.Generation = s.Serial + 1
	}
	if s.HostCredentials == nil {
		s.HostCredentials = make(map[string]HostCredential)
	}
	s.HostCredentials[c.HostID] = c
	events := []Event{{Type: event, Data: map[string]any{"host_id": c.HostID, "label": c.Label}}}
	serial := s.finish(&events, now)
	return Result{"host_id": c.HostID, "serial": serial, "revoked": c.Verifier == ""}, events, nil
}
