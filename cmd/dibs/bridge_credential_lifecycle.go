// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strconv"

	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/paths"
)

func (in bridgeCredentialInput) prepareLifecycle(
	line []byte, call bridgeCredentialCall,
) ([]byte, *bridgeCredentialCall, []byte) {
	name, _ := in.args["name"].(string)
	nonce, valid := credentialArgument(in.args, "nonce")
	if !valid {
		return line, nil, nil
	}
	record, err := call.store.onTransport(call.route.activation())
	if err != nil {
		return nil, nil, custodyReadRefusal(line, err)
	}
	if call.secondary || in.separateMailbox(record, name, nonce) {
		return in.prepareExplicitLifecycle(line, call, record, name, nonce)
	}
	if refusal := in.lifecycleRefusal(line, record); refusal != nil {
		return nil, nil, refusal
	}
	seed, explicit, err := in.initialCredentialNonce(call, record, name)
	if err != nil {
		return nil, nil, credentialRefusal(line, "cannot read the scoped recovery cache",
			"retry register after checking your private profile")
	}
	if explicit {
		return line, nil, nil
	}
	record, err = call.store.change(func(current *bridgeCredential) (bool, error) {
		return in.reserveLifecycle(current, record, name, seed)
	})
	if errors.Is(err, paths.ErrNonceScopeBusy) {
		return nil, nil, custodyReadRefusal(line, err)
	}
	if err != nil {
		return nil, nil, credentialRefusal(line, "cannot save bridge recovery intent", resumeBridgeHint)
	}
	call.lifecycle, call.nonce, call.resumeID = true, record.Nonce, record.ResumeID
	call.privateCredential = record.PrivateOrigin || record.Generation != 0
	call.priorName = record.Name
	delete(in.args, "nonce")
	in.setCredentialSession(call.session)
	if in.tool == "resume" {
		in.args["resume_id"] = record.ResumeID
	}
	return encodeCredentialCall(line, in, call)
}

func (in bridgeCredentialInput) lifecycleRefusal(line []byte, record bridgeCredential) []byte {
	switch {
	case in.tool == "register" && record.Agent != "" && record.Token == "":
		return credentialRefusal(line, "the board transport changed", resumeBridgeHint)
	case in.tool == "resume" && record.Nonce == "":
		return credentialRefusal(line, "this bridge has no saved recovery binding",
			"call register with your own name, or resume with an existing explicit nonce")
	default:
		return nil
	}
}

func (in bridgeCredentialInput) separateMailbox(record bridgeCredential, name, nonce string) bool {
	return in.args["parent"] != nil || in.args["parent_nonce"] != nil ||
		in.args["recover_from"] != nil || in.args["recovery_nonces"] != nil ||
		(record.Nonce != "" && name != "" && name != record.Name) ||
		(nonce != "" && nonce != bridgeCredentialValue && !record.ownsRecoveryNonce(nonce))
}

func (in bridgeCredentialInput) prepareExplicitLifecycle(
	line []byte, call bridgeCredentialCall, record bridgeCredential, name, nonce string,
) ([]byte, *bridgeCredentialCall, []byte) {
	if !call.secondary && record.ownsRecoveryNonce(nonce) && name != "" && name != record.Name {
		return nil, nil, credentialRefusal(line, "the recovery nonce belongs to the saved mailbox",
			"call register with your saved name and no nonce")
	}
	if in.usesManagedRecovery(record) || nonce == bridgeCredentialValue {
		return nil, nil, credentialRefusal(line, "a separate mailbox needs its own recovery identity",
			"register with your own name or resume with your own nonce")
	}
	if record.Nonce == "" && !call.secondary {
		return line, nil, nil
	}
	call.secondary, call.parentAgent = true, record.Agent
	scope := name
	if scope == "" {
		scope = fmtNonceDigest(nonce)
	}
	in.setCredentialSession(call.secondarySession(scope))
	return encodeCredentialCall(line, in, call)
}

// Only a nonce already attributed to this exact native session may be adopted
// from the legacy format. Multiple candidates stay on the existing explicit
// recovery path, which asks the daemon to arbitrate instead of guessing here.
func (in bridgeCredentialInput) initialCredentialNonce(
	call bridgeCredentialCall, record bridgeCredential, name string,
) (nonce string, explicit bool, err error) {
	if in.tool != "register" || record.Nonce != "" || name == "" {
		return "", false, nil
	}
	if nonce := pinnedNonce(); nonce != "" {
		return nonce, false, nil
	}
	input := in.args
	if _, present := input["cwd"]; !present {
		home, _ := os.UserHomeDir()
		if side, ok := readSidecarFile(home, strconv.Itoa(os.Getppid())); ok && side.CWD != "" {
			input = maps.Clone(input)
			input["cwd"] = side.CWD
		}
	}
	values, err := readBridgeCredentialMap(filepath.Join(call.store.dir, scopedNonceStore))
	if err != nil {
		return "", false, err
	}
	candidates := nonceCandidatesIn(values, projectKey(input), nonceCacheName(name, "harness-session:"+call.session))
	switch len(candidates) {
	case 0:
		return "", false, nil
	case 1:
		return candidates[0], false, nil
	default:
		return "", true, nil
	}
}

func (in bridgeCredentialInput) reserveLifecycle(
	current *bridgeCredential, prior bridgeCredential, name, seed string,
) (bool, error) {
	if current.Nonce != prior.Nonce || current.Agent != prior.Agent {
		return false, errors.New("credential binding changed")
	}
	if in.tool == "register" {
		if current.ResumeID != "" {
			return false, errors.New("resume is pending")
		}
		if current.Nonce != "" {
			return false, nil
		}
		if name == "" {
			return false, errors.New("missing agent name")
		}
		current.PrivateOrigin = seed == ""
		current.RotateOnAttach = seed != ""
		if seed == "" {
			seed = mintNonce()
		}
		if seed == "" {
			return false, errors.New("could not generate a recovery nonce")
		}
		current.Name, current.Nonce = name, seed
		return true, nil
	}
	if current.ResumeID != "" {
		return false, nil
	}
	id, _ := in.args["resume_id"].(string)
	if id == "" {
		id = mintNonce()
	}
	if id == "" {
		return false, errors.New("could not generate resume id")
	}
	current.ResumeID = id
	return true, nil
}

var publicCustodyFields = []string{
	"agent_id", "name", "serial", "activation", "resumed", "reattached",
	"token_rotated", "gate", "waiting", "status", "superseded",
}

func (c *bridgeCredentialCall) finish(line, reply []byte) (model []byte, observe bool) {
	if !matchingCredentialReply(line, reply) {
		return credentialRefusal(line, "the bridge could not match the reply to this call",
			"confirm the last result before retrying"), false
	}
	code := credentialErrorCode(reply)
	if c.joinedCache != nil && joinCredentialError(code) {
		c.joinedCache.clear()
	}
	id, token := agentIDIn(reply), agentTokenIn(reply)
	switch {
	case c.secondary:
		return c.finishExplicit(line, reply, id, token)
	case c.lifecycle && id != "" && token != "":
		name := readCredentialNameReply(reply).nameFor(toolNameOf(line), id)
		if err := c.commit(id, token, name); err != nil {
			return credentialRefusal(line, "the board answered but its bridge credential could not be saved",
				resumeBridgeHint), true
		}
		saved := scrubCredentialLifecycle(reply)
		if saved == nil {
			return credentialRefusal(line, "the bridge could not render the registration receipt",
				"call check_in with no token"), true
		}
		return saved, true
	case c.lifecycle:
		return c.publicReply(line, reply, code, "the board did not confirm the managed registration"), false
	default:
		c.rememberBoardName(toolNameOf(line), reply)
		return c.publicReply(line, reply, code, "the board did not accept the managed call"), true
	}
}

func (c *bridgeCredentialCall) finishExplicit(line, reply []byte, id, token string) ([]byte, bool) {
	tool := toolNameOf(line)
	if (tool != "register" && tool != "resume") || id == "" || token == "" {
		return reply, true
	}
	if id == c.parentAgent {
		return credentialRefusal(line, "the separate registration matched the managed mailbox",
			"register under your own name"), false
	}
	if err := c.store.rememberExplicit(id, token); err != nil {
		slog.Warn("could not remember an explicit mailbox; its credential remains in the reply")
	}
	return reply, true
}

func (c *bridgeCredentialCall) commit(id, token string, name credentialName) error {
	_, err := c.store.change(func(current *bridgeCredential) (bool, error) {
		if current.Nonce != c.nonce || current.ResumeID != c.resumeID ||
			(current.Agent != "" && current.Agent != id) {
			return false, errors.New("credential recovery changed before it was saved")
		}
		current.Agent, current.Token, current.Transport = id, token, c.route.activation()
		name.save(current, c.priorName)
		if c.resumeID != "" {
			current.ResumeID = ""
		}
		return true, nil
	})
	return err
}

func (s bridgeCredentialStore) rememberExplicit(id, token string) error {
	_, err := s.change(func(current *bridgeCredential) (bool, error) {
		if current.Nonce == "" || current.Agent == id || sameBridgeCredential(current.Token, token) {
			return false, errors.New("explicit reply matches the managed mailbox")
		}
		if current.Explicit == nil {
			current.Explicit = make(map[string]string)
		}
		for digest, agent := range current.Explicit {
			if agent == id {
				delete(current.Explicit, digest)
			}
		}
		current.Explicit[fmtNonceDigest(token)] = id
		return true, nil
	})
	return err
}

func scrubCredentialLifecycle(reply []byte) []byte {
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(reply, &envelope) != nil || len(envelope.Result.Content) != 1 {
		return nil
	}
	var body map[string]any
	if json.Unmarshal([]byte(envelope.Result.Content[0].Text), &body) != nil {
		return nil
	}
	out := map[string]any{
		"credential_mode": "bridge",
		"credential_hint": "the bridge holds your credentials; omit token and nonce",
	}
	for _, field := range publicCustodyFields {
		if value, ok := body[field]; ok {
			out[field] = value
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil
	}
	line, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": envelope.ID,
		"result": map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}},
	})
	return line
}

func joinCredentialError(code string) bool {
	switch code {
	case "E_HOST_CREDENTIAL", "E_HOST_SCOPE", "E_BAD_TOKEN", "E_BAD_NONCE":
		return true
	default:
		return false
	}
}

func (c *bridgeCredentialCall) publicReply(line, reply []byte, code, message string) []byte {
	for _, value := range []string{c.token, c.nonce} {
		if value != "" && credentialLiteralIn(reply, value) {
			return credentialRefusal(line, message, resumeBridgeHint)
		}
	}
	switch code {
	case "E_BAD_TOKEN", "E_BAD_NONCE":
		return credentialRefusal(line, message, resumeBridgeHint)
	}
	return reply
}

func credentialErrorCode(reply []byte) string {
	var envelope struct {
		Error struct {
			Data struct{ Code string } `json:"data"`
		} `json:"error"`
		Result struct {
			IsError bool
			Content []struct{ Text string }
		} `json:"result"`
	}
	if json.Unmarshal(reply, &envelope) != nil {
		return ""
	}
	if code := envelope.Error.Data.Code; code != "" {
		return code
	}
	var body struct{ Code string }
	if envelope.Result.IsError && len(envelope.Result.Content) == 1 {
		_ = json.Unmarshal([]byte(envelope.Result.Content[0].Text), &body)
	}
	return body.Code
}

func credentialLiteralIn(reply []byte, value string) bool {
	if bytes.Contains(reply, []byte(value)) {
		return true
	}
	// Error data can include string-encoded JSON. Check quoted forms as well
	// so a recovery nonce carrying JSON escapes is still removed.
	quoted, _ := json.Marshal(value)
	nested, _ := json.Marshal(string(quoted))
	return bytes.Contains(reply, quoted[1:len(quoted)-1]) || bytes.Contains(reply, nested[1:len(nested)-1])
}

func managedOpeningMethod(method string) bool {
	return method == "tools/list" || method == "initialize" || method == "server/discover"
}

func managedOpeningReply(method string, reply []byte) []byte {
	var env map[string]any
	if json.Unmarshal(reply, &env) != nil {
		return reply
	}
	result, ok := env["result"].(map[string]any)
	if !ok {
		return reply
	}
	if method == "tools/list" {
		managedToolList(result)
	} else if instructions, ok := result["instructions"].(string); ok {
		result["instructions"] = mcp.BridgeManagedInstructions(instructions)
	}
	if method != "initialize" {
		result["ttlMs"], result["cacheScope"] = 0, "private"
	}
	wire, err := json.Marshal(env)
	if err != nil {
		return reply
	}
	return wire
}

func managedToolList(result map[string]any) {
	tools, _ := result["tools"].([]any)
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		name, _ := tool["name"].(string)
		schema, _ := tool["inputSchema"].(map[string]any)
		properties, _ := schema["properties"].(map[string]any)
		optional := map[string]bool{"token": true}
		if name == "register" || name == "resume" {
			optional["nonce"], optional["resume_id"] = true, true
		}
		adjustManagedCredentialSchema(schema, properties, optional)
		switch name {
		case "register":
			tool["description"] = "Register your role on Dibs. Omit nonce for your own mailbox. " +
				"The bridge keeps its credentials. A separate agent or an explicit nonce uses explicit credentials."
		case "resume":
			tool["description"] = "Recover the bridge's existing mailbox. " +
				"Omit nonce and resume_id to let the bridge handle the retry."
		}
	}
}

func adjustManagedCredentialSchema(schema, properties map[string]any, optional map[string]bool) {
	if list, ok := schema["required"].([]any); ok {
		kept := make([]any, 0, len(list))
		for _, item := range list {
			key, _ := item.(string)
			if !optional[key] {
				kept = append(kept, item)
			}
		}
		schema["required"] = kept
	}
	for _, field := range []string{"token", "nonce"} {
		if property, ok := properties[field].(map[string]any); ok && optional[field] {
			property["description"] = "Omit for your bridge-managed mailbox, or use \"" + bridgeCredentialValue +
				"\" in a cached schema. Supply an explicit credential only for a separate mailbox."
		}
	}
}
