// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/agenxy/dibs/internal/mcp"
)

type stagedBridgeRotation struct {
	Token string `json:"token"`
	Nonce string `json:"nonce"`
}

var (
	errRotationCredential  = errors.New("the board did not accept the presented mailbox credential")
	errRotationUnsupported = errors.New("the board does not support credential rotation")
)

// The first custody release did not save the origin of a managed nonce.
// Adopt an existing record only when the same native session has the exact
// nonce in its legacy scoped cache. Never infer prior exposure from the name.
func (in bridgeCredentialInput) rememberEarlierExplicitCustody(call bridgeCredentialCall) error {
	record, err := call.store.change(nil)
	if err != nil || record.Agent == "" || record.Generation != 0 || record.PrivateOrigin || record.RotateOnAttach {
		return err
	}
	in.tool = "register"
	seed, _, err := in.initialCredentialNonce(call, bridgeCredential{}, record.Name)
	if err != nil || seed == "" || !sameBridgeCredential(seed, record.Nonce) {
		return err
	}
	_, err = call.store.change(func(current *bridgeCredential) (bool, error) {
		if current.Agent != record.Agent || current.Nonce != seed || current.Generation != 0 ||
			current.PrivateOrigin || current.RotateOnAttach {
			return false, nil
		}
		current.RotateOnAttach = true
		return true, nil
	})
	return err
}

func (r *bridgeCredential) rotationDue(activation string) bool {
	return r.RotateOnAttach && r.Rotation == nil && r.Agent != "" &&
		r.Token != "" && r.Transport == activation && r.ResumeID == ""
}

func (s bridgeCredentialStore) stageCredentialRotation(activation string) (bridgeCredential, error) {
	record, err := s.read()
	if err != nil || !record.rotationDue(activation) {
		return record, err
	}
	return s.change(func(record *bridgeCredential) (bool, error) {
		if !record.rotationDue(activation) {
			return false, nil
		}
		token, nonce := mintNonce(), mintNonce()
		if token == "" || nonce == "" {
			return false, errors.New("unable to stage mailbox credential rotation")
		}
		record.Rotation = &stagedBridgeRotation{Token: token, Nonce: nonce}
		return true, nil
	})
}

// Only verified calls for the primary lane reach here. The staged pair is
// durable before the first request, including when its reply is lost.
func (b *bridgeBootstrap) reconcileCredentialRotation(call bridgeCredentialCall) (bridgeCredential, error) {
	activation := call.route.activation()
	record, err := call.store.stageCredentialRotation(activation)
	if err != nil || record.Rotation == nil {
		return record, err
	}
	// Prove an earlier commit first. Only an explicit refusal permits trying
	// the old token. Another bridge can win between the two requests.
	present := func(token string) error {
		return b.exchangeCredentialRotation(call, record, token)
	}
	err = present(record.Rotation.Token)
	if errors.Is(err, errRotationCredential) && record.Transport == activation && record.Token != "" {
		err = present(record.Token)
		if errors.Is(err, errRotationCredential) {
			err = present(record.Rotation.Token)
		}
	}
	if err != nil {
		return record, err
	}
	return call.store.change(func(current *bridgeCredential) (bool, error) {
		if current.Agent != record.Agent {
			return false, errors.New("mailbox changed during credential rotation")
		}
		if current.Generation == record.Generation+1 && current.Token == record.Rotation.Token &&
			current.Nonce == record.Rotation.Nonce {
			return false, nil // another bridge committed the same durable intent
		}
		if current.Generation != record.Generation || current.Rotation == nil || *current.Rotation != *record.Rotation {
			return false, errors.New("saved credential rotation changed")
		}
		current.RetiredNonceDigest = fmtNonceDigest(current.Nonce)
		current.Token, current.Nonce = record.Rotation.Token, record.Rotation.Nonce
		current.Generation, current.Transport = record.Generation+1, activation
		current.RotateOnAttach, current.Rotation = false, nil
		return true, nil
	})
}

func (b *bridgeBootstrap) exchangeCredentialRotation(
	call bridgeCredentialCall, record bridgeCredential, token string,
) error {
	params := mcp.CredentialRotationParams{
		AgentID: record.Agent, SessionID: call.session, Token: token,
		NewToken: record.Rotation.Token, NewNonce: record.Rotation.Nonce, ExpectedGeneration: &record.Generation,
	}
	line, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "dibs-credential-rotation", "method": mcp.CredentialRotationMethod, "params": params,
	})
	if err != nil {
		return err
	}
	req, err := bridgePostRequest(b.endpoint, b.secret, line, false)
	if err != nil {
		return errors.New("unable to prepare credential rotation")
	}
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	// The same guarded transport pins board and host authority here and on
	// normal managed calls. Never forward this as a model tool result.
	req = configureCredentialRequest(req.WithContext(ctx), &bridgeCredentialCall{route: call.route, background: true})
	response, err := b.client.Do(req)
	if err != nil {
		return errors.New("credential rotation needs confirmation from the board")
	}
	defer func() { _ = response.Body.Close() }()
	var reply struct {
		ID     string
		Result struct {
			Agent      string `json:"agent_id"`
			Generation uint64 `json:"credential_generation"`
			Serial     uint64 `json:"serial"`
		}
		Error struct {
			Code int
			Data struct{ Code string }
		}
	}
	if response.StatusCode != http.StatusOK ||
		json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&reply) != nil ||
		reply.ID != "dibs-credential-rotation" {
		return errors.New("credential rotation receipt was not confirmed")
	}
	if reply.Error.Code == -32601 {
		return errRotationUnsupported
	}
	if reply.Error.Data.Code == "E_BAD_TOKEN" {
		return errRotationCredential
	}
	if reply.Result.Agent != record.Agent || reply.Result.Generation != record.Generation+1 || reply.Result.Serial == 0 {
		return errors.New("credential rotation was not confirmed")
	}
	return nil
}

// Rotation happens through its own RPC. The older lifecycle reply still
// supplies the request to observers, so replace its token privately before
// they start a subscription. The model reply has already been scrubbed.
func observeRotatedCredential(reply []byte, token string) []byte {
	var env struct {
		Result struct {
			Content []struct{ Text string }
		}
	}
	if json.Unmarshal(reply, &env) != nil || len(env.Result.Content) != 1 {
		return reply
	}
	var body map[string]any
	if json.Unmarshal([]byte(env.Result.Content[0].Text), &body) != nil {
		return reply
	}
	body["token"] = token
	text, err := json.Marshal(body)
	if err != nil {
		return reply
	}

	out, _ := json.Marshal(map[string]any{
		"result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(text)}}},
	})
	return out
}
