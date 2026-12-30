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

	"github.com/agenxy/dibs/internal/core"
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
	if !call.secondary && record.NonceRejected {
		switch {
		case in.tool == "register" && nonce == "" && !in.explicitLifecycle():
			return in.prepareReplacementMailbox(line, call, record, name)
		case in.tool == "resume" && !in.separateMailbox(record, name, nonce):
			return nil, nil, rejectedMailboxRefusal(line, record)
		}
	}
	if call.secondary || in.separateMailbox(record, name, nonce) {
		return in.prepareExplicitLifecycle(line, call, record, name, nonce)
	}
	return in.prepareManagedLifecycle(line, call, record, name)
}

func (in bridgeCredentialInput) prepareManagedLifecycle(
	line []byte, call bridgeCredentialCall, record bridgeCredential, name string,
) ([]byte, *bridgeCredentialCall, []byte) {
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
	call.lifecycle, call.nonce, call.resumeID, call.savedAgent = true, record.Nonce, record.ResumeID, record.Agent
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
	return in.explicitLifecycle() ||
		(record.Nonce != "" && name != "" && name != record.Name) ||
		(nonce != "" && nonce != bridgeCredentialValue && !record.ownsRecoveryNonce(nonce))
}

func (in bridgeCredentialInput) explicitLifecycle() bool {
	return in.args["parent"] != nil || in.args["parent_nonce"] != nil ||
		in.args["recover_from"] != nil || in.args["recovery_nonces"] != nil
}

func (in bridgeCredentialInput) prepareReplacementMailbox(
	line []byte, call bridgeCredentialCall, prior bridgeCredential, name string,
) ([]byte, *bridgeCredentialCall, []byte) {
	if name == "" || name == prior.Name {
		return nil, nil, rejectedMailboxRefusal(line, prior)
	}
	saved, err := call.store.change(func(current *bridgeCredential) (bool, error) {
		if !current.NonceRejected || current.Nonce != prior.Nonce || current.Agent != prior.Agent {
			return false, errors.New("saved mailbox changed")
		}
		if staged := current.Replacement; staged != nil {
			if staged.Name != name && !staged.CanChangeName {
				return false, nil
			}
			staged.Name, staged.CanChangeName = name, false
			staged.Attempt++
			return true, nil
		}
		nonce := mintNonce()
		if nonce == "" {
			return false, errors.New("could not generate a replacement recovery nonce")
		}
		current.Replacement = &bridgeMailboxReplacement{Name: name, Nonce: nonce, Attempt: 1}
		return true, nil
	})
	if err != nil {
		return nil, nil, custodyReadRefusal(line, err)
	}
	if saved.Replacement.Name != name {
		return nil, nil, rejectedMailboxRefusal(line, saved)
	}
	call.lifecycle, call.privateCredential = true, true
	call.nonce, call.priorName, call.savedAgent = saved.Replacement.Nonce, name, saved.Agent
	call.replacement, call.resumeID = saved.Replacement, saved.ResumeID
	call.rejectedNonce = saved.Nonce
	delete(in.args, "nonce")
	// The former explicit mailbox can still hold the harness session. A
	// new registration uses its own scope and leaves that holder alone.
	// The receipt still installs this pair in the primary bridge cache.
	in.setCredentialSession(call.secondarySession("replacement:" + saved.Replacement.Nonce))
	return encodeCredentialCall(line, in, call)
}

func rejectedMailboxRefusal(line []byte, record bridgeCredential) []byte {
	hint := "call register with a new name and no nonce"
	if record.Replacement != nil && !record.Replacement.CanChangeName {
		hint = "retry register with name " + strconv.Quote(record.Replacement.Name) + " and no nonce"
	}
	if id := possiblePriorMailbox(record); id != "" {
		hint += "; then ask the coordinator to review possible mailbox " + strconv.Quote(id) +
			" with send(to:\"coordinator\", type:\"request\", adopt:" + strconv.Quote(id) + ")"
	} else {
		hint += "; ask the coordinator to review an adoption if you need an earlier mailbox"
	}
	hint += "; after any adoption approval, call check_in without a token"
	return credentialRefusal(line, "the board does not recognize the saved recovery nonce", hint)
}

func possiblePriorMailbox(record bridgeCredential) string {
	if record.Agent != "" {
		return record.Agent
	}
	one := ""
	for _, id := range record.Explicit {
		if one != "" && one != id {
			return ""
		}
		one = id
	}
	return one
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

var errUnprovedMailboxMerge = errors.New("board did not prove the mailbox merge")

func (c *bridgeCredentialCall) finish(line, reply []byte) (model []byte, observe bool) {
	if !matchingCredentialReply(line, reply) {
		return credentialRefusal(line, "the bridge could not match the reply to this call",
			"confirm the last result before retrying"), false
	}
	failure := readCredentialFailure(reply)
	if c.joinedCache != nil && joinCredentialError(failure.Code) {
		c.joinedCache.clear()
	}
	id, token := agentIDIn(reply), agentTokenIn(reply)
	switch {
	case c.secondary:
		return c.finishExplicit(line, reply, id, token)
	case c.isDefinitiveUnknownNonce(failure):
		return c.finishUnknownNonce(line)
	case c.lifecycle && id != "" && token != "":
		return c.finishConfirmedLifecycle(line, reply, id, token)
	case c.replacement != nil && definiteReplacementRefusal(failure.Code):
		return c.finishRefusedReplacement(line, failure)
	case c.lifecycle:
		return c.publicReply(line, reply, failure.Code, "the board did not confirm the managed registration"), false
	default:
		c.rememberBoardName(toolNameOf(line), reply)
		return c.publicReply(line, reply, failure.Code, "the board did not accept the managed call"), true
	}
}

func (c *bridgeCredentialCall) isDefinitiveUnknownNonce(failure credentialFailure) bool {
	return c.lifecycle && c.resumeID != "" && c.replacement == nil &&
		failure.Code == "E_BAD_NONCE" && failure.Message == "unknown nonce"
}

func (c *bridgeCredentialCall) finishConfirmedLifecycle(line, reply []byte, id, token string) ([]byte, bool) {
	receipt := readCredentialNameReply(reply)
	name := receipt.nameFor(toolNameOf(line), id)
	err := c.commit(id, token, name, receipt.ResumeMerge)
	if errors.Is(err, errUnprovedMailboxMerge) {
		return credentialRefusal(line, "the board did not prove the saved mailbox's merge",
			"call register with a different name and no nonce to obtain an explicit token. "+
				"Then use that token in send(to:\"coordinator\", type:\"request\", adopt:"+strconv.Quote(id)+
				") and ask the coordinator to verify the possible survivor before approving"), false
	}
	if err != nil {
		return credentialRefusal(line, "the board answered but its bridge credential could not be saved",
			resumeBridgeHint), true
	}
	saved := scrubCredentialLifecycle(reply, c.replacement != nil)
	if saved == nil {
		return credentialRefusal(line, "the bridge could not render the registration receipt",
			"call check_in with no token"), true
	}
	return saved, true
}

func (c *bridgeCredentialCall) finishUnknownNonce(line []byte) ([]byte, bool) {
	record, err := c.store.change(func(current *bridgeCredential) (bool, error) {
		if current.Nonce != c.nonce || current.ResumeID != c.resumeID || current.Agent != c.savedAgent {
			return false, errors.New("saved mailbox changed before its refusal arrived")
		}
		current.NonceRejected = true
		return true, nil
	})
	if err != nil {
		return custodyReadRefusal(line, err), false
	}
	return rejectedMailboxRefusal(line, record), false
}

func definiteReplacementRefusal(code string) bool {
	// These decisions reject the register at admission or before the fold
	// can create a seat. Other failures keep the staged name for retry.
	switch code {
	case "E_TOO_LARGE", "E_BAD_ARG", "E_BAD_KIND", "E_NAME_TAKEN", "E_SERVICE_ADDRESS":
		return true
	default:
		return false
	}
}

func (c *bridgeCredentialCall) finishRefusedReplacement(line []byte, failure credentialFailure) ([]byte, bool) {
	_, err := c.store.change(func(current *bridgeCredential) (bool, error) {
		if !c.matchesStagedReplacement(current) {
			return false, errors.New("replacement changed before its refusal arrived")
		}
		// A retry keeps the staged nonce. Even if an earlier attempt did
		// create a seat, the board resolves that nonce before its name.
		current.Replacement.CanChangeName = true
		return true, nil
	})
	if err != nil {
		return custodyReadRefusal(line, err), false
	}
	message := "the board refused the replacement registration"
	detail := []byte(failure.Message)
	if failure.Message != "" && !credentialLiteralIn(detail, c.nonce) && !credentialLiteralIn(detail, c.rejectedNonce) {
		message += " (" + failure.Message + ")"
	}
	hint := "correct the input and call register with a valid new name and no nonce"
	return credentialRefusal(line, message, hint), false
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
		reply = withRecoveryCacheAdvice(reply, recoveryCacheAdvice{
			note: "The bridge could not remember this separate mailbox's token. Keep the returned token and your " +
				"recovery nonce. If the bridge refuses the token later, restore access to the local credential " +
				"cache and retry the same " + tool + ".",
		})
	}
	return reply, true
}

func (c *bridgeCredentialCall) commit(id, token string, name credentialName, proof *core.ResumeMergeProof) error {
	_, err := c.store.change(func(current *bridgeCredential) (bool, error) {
		if c.savedReceipt(current, id, token) {
			// The credential is already saved, by this bridge or another one.
			// The receipt can still carry a name changed elsewhere.
			return name.save(current, c.priorName), nil
		}
		if c.replacement != nil {
			if !c.matchesReplacement(current, id) {
				return false, errors.New("replacement mailbox changed before it was saved")
			}
			*current = bridgeCredential{Nonce: c.nonce, Name: c.priorName, PrivateOrigin: true, Explicit: current.Explicit}
		} else if current.Nonce != c.nonce || current.ResumeID != c.resumeID ||
			current.Agent != c.savedAgent || current.NonceRejected {
			return false, errors.New("credential recovery changed before it was saved")
		}
		if current.Agent != "" && current.Agent != id {
			if !c.matchesMerge(proof, id) {
				return false, errUnprovedMailboxMerge
			}
			current.Generation = proof.Generation
			current.RotateOnAttach, current.Rotation, current.RetiredNonceDigest = false, nil, ""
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

func (c *bridgeCredentialCall) savedReceipt(current *bridgeCredential, id, token string) bool {
	return current.Nonce == c.nonce && current.Agent == id && current.Token == token &&
		current.Transport == c.route.activation() && current.ResumeID == "" && !current.NonceRejected
}

func (c *bridgeCredentialCall) matchesReplacement(current *bridgeCredential, id string) bool {
	return c.matchesStagedReplacement(current) &&
		id != current.Agent && possiblePriorMailbox(*current) != id
}

func (c *bridgeCredentialCall) matchesStagedReplacement(current *bridgeCredential) bool {
	return current.NonceRejected && current.Nonce == c.rejectedNonce &&
		current.Agent == c.savedAgent && current.ResumeID == c.resumeID &&
		current.Replacement != nil && *current.Replacement == *c.replacement
}

func (c *bridgeCredentialCall) matchesMerge(proof *core.ResumeMergeProof, id string) bool {
	return c.resumeID != "" && proof != nil &&
		proof.Board == c.route.board && proof.From == c.savedAgent && proof.Into == id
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

func scrubCredentialLifecycle(reply []byte, replacement bool) []byte {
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
	hint := "the bridge holds your credentials; omit token and nonce"
	if replacement {
		hint += "; after adoption is approved, call check_in so the board can bind this session for wakes"
	}
	out := map[string]any{
		"credential_mode": "bridge",
		"credential_hint": hint,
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
	if code == "" && c.token != "" && credentialLiteralIn(reply, c.token) {
		reply = managedBoardPanelReply(line, reply, c.token)
	}
	for _, value := range []string{c.token, c.nonce, c.replyNonce} {
		if value != "" && credentialLiteralIn(reply, value) {
			return credentialRefusal(line,
				"the board answered, but the bridge withheld the answer because it contained a saved credential",
				"report the affected tool to the coordinator and check whether the call took effect before retrying")
		}
	}
	switch code {
	case "E_BAD_TOKEN", "E_BAD_NONCE":
		return credentialRefusal(line, message, resumeBridgeHint)
	}
	return reply
}

type credentialFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func readCredentialFailure(reply []byte) credentialFailure {
	var envelope struct {
		Error struct {
			Message string            `json:"message"`
			Data    credentialFailure `json:"data"`
		} `json:"error"`
		Result struct {
			IsError bool
			Content []struct{ Text string }
		} `json:"result"`
	}
	if json.Unmarshal(reply, &envelope) != nil {
		return credentialFailure{}
	}
	if code := envelope.Error.Data.Code; code != "" {
		return credentialFailure{Code: code, Message: envelope.Error.Message}
	}
	var body credentialFailure
	if envelope.Result.IsError && len(envelope.Result.Content) == 1 {
		_ = json.Unmarshal([]byte(envelope.Result.Content[0].Text), &body)
	}
	return body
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
