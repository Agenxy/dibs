// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"time"

	"github.com/agenxy/dibs/internal/mcp"
)

func (b *bridgeBootstrap) prepareTokenReplacement(
	line []byte, in bridgeCredentialInput, call bridgeCredentialCall,
) ([]byte, *bridgeCredentialCall, []byte) {
	token, _ := credentialArgument(in.args, "token")
	if token == "" || token == bridgeCredentialValue || in.tool == "register" || in.tool == "resume" {
		return nil, nil, nil // normal managed or lifecycle path
	}
	saved, err := call.store.read()
	if err != nil {
		return nil, nil, custodyReadRefusal(line, err)
	}
	if saved.permitsExplicitToken(token) || sameBridgeCredential(token, saved.Token) {
		return nil, nil, nil
	}
	if !saved.canConfirmReplacement(call.route.activation()) || !b.confirmReplacementToken(call, saved, token) {
		return nil, nil, credentialRefusal(line, "the board did not confirm a replacement token for this bridge's seat",
			"omit token and retry; if check_in refuses the saved credential, "+resumeBridgeHint)
	}
	current, err := credentialRouteFor(b.route)
	if err != nil || current != call.route {
		return nil, nil, credentialRefusal(line, "the verified board route changed while checking the token",
			resumeBridgeHint)
	}
	if err := call.store.saveReplacementToken(saved, token); err != nil {
		return nil, nil, credentialRefusal(line, "the confirmed token could not replace the saved credential",
			"retry the same call once, or "+resumeBridgeHint)
	}
	b.rememberManagedHandoff(call.store.key, token, call.route)
	delete(in.args, "token")
	call.token, call.priorName = token, saved.Name
	return encodeCredentialCall(line, in, call)
}

// An older record without an authenticated serial cannot establish that
// this is the same incarnation of a seat whose ID may have been reused.
func (r bridgeCredential) canConfirmReplacement(transport string) bool {
	return r.NameSerial != 0 && r.Token != "" && r.Transport == transport &&
		r.ResumeID == "" && !r.NonceRejected && r.Rotation == nil
}

func (s bridgeCredentialStore) saveReplacementToken(saved bridgeCredential, token string) error {
	_, err := s.change(func(current *bridgeCredential) (bool, error) {
		if !reflect.DeepEqual(*current, saved) {
			return false, errors.New("saved mailbox changed before its replacement token was confirmed")
		}
		current.Token = token
		return true, nil
	})
	return err
}

func (b *bridgeBootstrap) confirmReplacementToken(
	call bridgeCredentialCall, saved bridgeCredential, token string,
) bool {
	const proofID = "dibs-confirm-replacement-token"
	const request = `{"jsonrpc":"2.0","id":"` + proofID + `","method":"` + mcp.CredentialConfirmationMethod + `"}`
	req, err := bridgePostRequest(b.endpoint, b.secret, []byte(request), false)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	req = configureCredentialRequest(req.WithContext(ctx), &bridgeCredentialCall{
		route: call.route, token: token, background: true,
	})
	resp, err := b.client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	const limit = 8 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || resp.StatusCode != http.StatusOK {
		return false
	}
	var reply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      string          `json:"id"`
		Error   json.RawMessage `json:"error"`
		Result  struct {
			AgentID       string `json:"agent_id"`
			NodeID        string `json:"node_id"`
			CreatedSerial uint64 `json:"created_serial"`
		} `json:"result"`
	}
	return json.Unmarshal(body, &reply) == nil && reply.JSONRPC == "2.0" && reply.ID == proofID &&
		len(reply.Error) == 0 && reply.Result.AgentID == saved.Agent && reply.Result.NodeID == call.route.board &&
		reply.Result.CreatedSerial != 0 && reply.Result.CreatedSerial <= saved.NameSerial
}
