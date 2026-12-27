// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/hex"
	"time"
)

// #nosec G101 -- these are public operation, feature, and event identifiers.
const (
	OpRotateAgentCredentials   = "rotate_agent_credentials"
	FeatureAgentCredentialPair = "agent-credential-pair/v1"
	AgentCredentialsRotated    = "agent.credentials_rotated"
)

func (s *State) admitAgentCredentialRotation(op *Op) error {
	agent := s.AgentByToken(op.Token)
	if agent == nil || agent.ID != op.To || agent.Status == StatusClosed {
		return ErrBadToken
	}
	if s.ReservedIdentityRow(agent.ID) {
		return ErrHumanIdentity
	}
	if _, held := s.StreamStanding(op.Token, op.SessionID); op.SessionID == "" || !held {
		return errf("E_CREDENTIAL_SESSION", "retry through this mailbox's current bridge",
			"rotation needs the current session")
	}
	if !validRotationCredential(op.NewToken) || !validRotationCredential(op.MintedNonce) ||
		constEq(op.NewToken, op.MintedNonce) {
		return errf("E_BAD_ARG", "stage a distinct random token and nonce in the bridge before retrying",
			"invalid replacement pair")
	}
	if rotationAlreadyCommitted(agent, op) {
		return nil
	}
	if agent.CredentialGeneration != op.ExpectedCredentialGeneration {
		return errf("E_CREDENTIAL_GENERATION", "reconcile the saved pair and generation before retrying",
			"the mailbox credentials changed")
	}
	if s.AgentByToken(op.NewToken) != nil || s.Nonces[op.MintedNonce] != "" {
		return errf("E_BAD_ARG", "stage a new random pair", "a replacement credential is already in use")
	}
	return s.MergedNonceError(op.MintedNonce)
}

func validRotationCredential(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func rotationAlreadyCommitted(agent *Agent, op *Op) bool {
	return agent.CredentialGeneration > 0 && agent.CredentialGeneration-1 == op.ExpectedCredentialGeneration &&
		constEq(agent.Token, op.NewToken) && constEq(agent.Nonce, op.MintedNonce)
}

func (s *State) applyAgentCredentialRotation(agent *Agent, op *Op) (Result, []Event) {
	if rotationAlreadyCommitted(agent, op) {
		return credentialRotationReceipt(agent), nil
	}
	if s.MergedNonces == nil {
		s.MergedNonces = map[string]MergedNonce{}
	}
	for nonce, owner := range s.Nonces {
		if owner == agent.ID {
			s.MergedNonces[nonce] = MergedNonce{Rotated: true, From: agent.ID, Serial: s.Serial + 1}
			delete(s.Nonces, nonce)
		}
	}
	for key, receipt := range s.Dedup {
		if receipt != nil && receipt.Agent == agent.ID && receipt.Token != "" {
			delete(s.Dedup, key)
		}
	}
	agent.Token, agent.Nonce = op.NewToken, op.MintedNonce
	agent.BridgeCredentialCustody = true
	// Credential-less reattach must remain unavailable to callers of legacy register.
	agent.NonceMinted = false
	s.Nonces[agent.Nonce] = agent.ID
	agent.CredentialGeneration++
	agent.CredentialRotationSerial = s.Serial + 1
	s.recordSeatHold(op, agent, "credential_rotation")
	events := []Event{{Type: AgentCredentialsRotated, Agent: agent.ID}}
	return credentialRotationReceipt(agent), events
}

func credentialRotationReceipt(agent *Agent) Result {
	return Result{
		"agent_id": agent.ID, "credential_generation": agent.CredentialGeneration,
		"serial": agent.CredentialRotationSerial,
	}
}

// HasAgentCredentialData is independent of the writer's feature marker so
// compaction can still require the right reader if the marker is absent.
func (s *State) HasAgentCredentialData() bool {
	for _, a := range s.Agents {
		if a != nil && (a.BridgeCredentialCustody || a.CredentialGeneration != 0) {
			return true
		}
	}
	for _, retired := range s.MergedNonces {
		if retired.Rotated {
			return true
		}
	}
	return false
}

// A lifecycle reply issued to an explicit client can expose the credential
// again. Custody evidence follows the reply that actually disclosed it.
func (s *State) recordCredentialCustody(
	op *Op, before uint64, res Result, events []Event, now time.Time, err error,
) (Result, []Event, error) {
	if err != nil {
		return res, events, err
	}
	id, _ := res["agent_id"].(string)
	token, _ := res["token"].(string)
	a := s.Agents[id]
	if a == nil || token == "" || a.BridgeCredentialCustody == op.BridgeCredentialCustody {
		return res, events, nil
	}
	a.BridgeCredentialCustody = op.BridgeCredentialCustody
	if before == s.Serial {
		events = append(events, Event{Type: "agent.updated", Agent: id})
		s.finish(&events, now)
		res["serial"] = s.Serial
	}
	return res, events, nil
}
