// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"context"
	"encoding/json"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/localtransport"
)

// The bridge credential methods are private and absent from the tool catalog.
const (
	CredentialRotationMethod      = "dibs/credentials/rotate"
	CredentialConfirmationMethod  = "dibs/credentials/confirm-token"
	BridgeCredentialCustodyHeader = "X-Dibs-Bridge-Custody" //nolint:gosec // G101: public header name.
)

type credentialCustodyKey struct{}

func withBridgeCredentialCustody(ctx context.Context, value string) context.Context {
	if _, invited := engine.InvitationFrom(ctx); !invited && value == "1" {
		return context.WithValue(ctx, credentialCustodyKey{}, true)
	}
	return ctx
}

// CredentialRotationParams carries a new pair on the authenticated bridge control path.
type CredentialRotationParams struct {
	AgentID            string  `json:"agent_id"`
	Token              string  `json:"token"`
	SessionID          string  `json:"session_id"`
	NewToken           string  `json:"new_token"`
	NewNonce           string  `json:"new_nonce"`
	ExpectedGeneration *uint64 `json:"expected_generation"`
}

func (s *Server) rotateAgentCredentials(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var p CredentialRotationParams
	lim := core.DefaultLimits()
	if json.Unmarshal(raw, &p) != nil || p.ExpectedGeneration == nil ||
		len(p.AgentID) > lim.MaxIDBytes || len(p.SessionID) > lim.MaxNameBytes ||
		len(p.Token) > lim.MaxIDBytes {
		return nil, &rpcError{
			Code: -32602, Message: "invalid bridge credential rotation request",
			Data: hint("retry with the same prepared rotation from the bridge"),
		}
	}
	result, err := s.eng.Do(ctx, &core.Op{
		Kind: core.OpRotateAgentCredentials, To: p.AgentID, Token: p.Token,
		SessionID: p.SessionID, NewToken: p.NewToken, MintedNonce: p.NewNonce,
		ExpectedCredentialGeneration: *p.ExpectedGeneration,
	})
	if err != nil {
		return nil, rpcErrFrom(err)
	}
	return result, nil
}

func (s *Server) confirmBridgeCredential(ctx context.Context, token string) (any, *rpcError) {
	_, joined := engine.HostPrincipalFrom(ctx)
	if _, invited := engine.InvitationFrom(ctx); invited || (!localtransport.IsLocal(ctx) && !joined) {
		return nil, rpcErrFrom(core.HostScopeError())
	}
	if token == "" || len(token) > core.DefaultLimits().MaxIDBytes {
		return nil, rpcErrFrom(core.ErrBadToken)
	}
	result, err := s.eng.ConfirmBridgeCredential(engine.WithHostAgentToken(ctx, token), token)
	if err != nil {
		return nil, rpcErrFrom(err)
	}
	return result, nil
}
