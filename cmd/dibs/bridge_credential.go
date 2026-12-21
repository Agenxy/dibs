// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/mcp"

	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
)

const (
	managedBridgeFlag     = "--managed-credentials"
	bridgeCredentialValue = "use-dibs-bridge"
	resumeBridgeHint      = "call resume with nonce \"use-dibs-bridge\" to recover the session's existing mailbox"
)

type bridgeCredentialRoute struct {
	profile bridgeProfile
	origin  string
	digest  [sha256.Size]byte
}

type bridgeCredentialCall struct {
	route     bridgeCredentialRoute
	store     bridgeCredentialStore
	token     string
	nonce     string
	resumeID  string
	lifecycle bool
	secondary bool
	session   string
	childID   string
}

type bridgeCredentialContext struct{}

type bridgeCredentialInput struct {
	message map[string]any
	params  map[string]any
	args    map[string]any
	tool    string
}

func nativeClaudeCredentialScope() string {
	if remoteSession || !localtransport.Supported() || !clientIs("claude") || !qualifiedClaudeVersion() {
		slog.Debug("managed Claude lane: unsupported client or version")
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	side, ok := readSidecarFile(home, strconv.Itoa(os.Getppid()))
	if !ok {
		slog.Debug("managed Claude lane: native parent sidecar unavailable")
		return ""
	}
	if _, ok := harnessenv.ClaudeProcessForBridge(os.Getpid(), bridgeStarted(), side.SessionID); !ok {
		slog.Debug("managed Claude lane: native process proof unverified")
		return ""
	}
	return "claude:" + side.SessionID
}

func qualifiedClaudeVersion() bool {
	// 2.1.310 is the oldest release qualified for the full plugin hook
	// matrix, including background calls and failed hooks.
	version, _ := lastClientInfo["version"].(string)
	if patch, ok := strings.CutPrefix(version, "2.1."); ok {
		n, err := strconv.Atoi(patch)
		return err == nil && n >= 310
	}
	return false
}

func credentialRouteFor(route *bridgeRoute) (bridgeCredentialRoute, error) {
	profile, origin, err := route.current(false)
	if err != nil {
		return bridgeCredentialRoute{}, err
	}
	switch {
	case profile.joined:
		key, err := readHostCredential(profile.dir)
		return bridgeCredentialRoute{profile, origin, sha256.Sum256([]byte(key))}, err
	case profile.kind == localtransport.Local:
		key, err := localSecretIn(profile.dir)
		return bridgeCredentialRoute{profile, origin, sha256.Sum256([]byte(key))}, err
	default:
		return bridgeCredentialRoute{}, errors.New("managed credentials require a private local or joined profile")
	}
}

func (f bridgeCredentialRoute) store(scope string) bridgeCredentialStore {
	return newBridgeCredentialStore(f.profile.dir, scope, f.origin+"\\x00"+hex.EncodeToString(f.digest[:]))
}

func (f bridgeCredentialRoute) verify(profile bridgeProfile, origin string) bool {
	return f.profile == profile && f.origin == origin
}

func (f bridgeCredentialRoute) matchesCredential(r *http.Request) bool {
	key := r.Header.Get("X-Dibs-Local")
	if f.profile.joined {
		key = r.Header.Get(hostauth.Header)
	}
	return key != "" && f.digest == sha256.Sum256([]byte(key))
}

func parseBridgeCredentialInput(line []byte) (bridgeCredentialInput, bool) {
	var msg map[string]any
	if json.Unmarshal(line, &msg) != nil || msg["method"] != "tools/call" || len(idOf(line)) == 0 {
		return bridgeCredentialInput{}, false
	}
	params, _ := msg["params"].(map[string]any)
	tool, _ := params["name"].(string)
	if tool == "" {
		return bridgeCredentialInput{}, false
	}
	args, ok := params["arguments"].(map[string]any)
	if !ok {
		if params["arguments"] != nil {
			return bridgeCredentialInput{}, false
		}
		args = map[string]any{}
		params["arguments"] = args
	}
	return bridgeCredentialInput{msg, params, args, tool}, true
}

func (in bridgeCredentialInput) setCredentialSession(scope string) {
	meta, _ := in.params["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		in.params["_meta"] = meta
	}
	delete(meta, "threadId")
	meta[mcp.SessionMetaKey] = scope
	if in.tool == "register" {
		in.args["session_id"] = scope
	}
}

func (c bridgeCredentialCall) secondarySession(name string) string {
	if c.childID != "" {
		name = c.childID
	}
	return "claude-child:" + fmtNonceDigest(c.session+"\\x00"+name)
}

func sameBridgeCredential(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func credentialRefusal(line []byte, message, hint string) []byte {
	reply, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": idOf(line), "error": map[string]any{
			"code": -32000, "message": message,
			"data": map[string]any{"code": "E_BRIDGE_CREDENTIAL", "hint": hint},
		},
	})
	return reply
}

func prepareBridgeCredential(
	line []byte, route *bridgeRoute, enabled bool,
) ([]byte, *bridgeCredentialCall, []byte) {
	if !enabled || methodOf(line) != "tools/call" {
		return line, nil, nil
	}
	in, ok := parseBridgeCredentialInput(line)
	if !ok {
		return line, nil, nil
	}
	stamp, marked := in.args[principalArgument]
	delete(in.args, principalArgument)
	if !marked {
		return line, nil, nil
	}
	sanitized, err := json.Marshal(in.message)
	if err != nil {
		return nil, nil, credentialRefusal(line, "cannot encode call arguments", "retry the same call")
	}
	line = sanitized
	scope := nativeClaudeCredentialScope()
	if scope == "" {
		return line, nil, nil
	}
	where, err := credentialRouteFor(route)
	if err != nil {
		return line, nil, nil
	}
	folder := principalDirectory(where.profile.dir)
	key, _ := stamp.(string)
	principal, accepted := consumePrincipalReceipt(folder, strings.TrimPrefix(scope, "claude:"),
		principalLane{PID: os.Getpid(), Start: bridgeStarted()}, in.tool, key, in.args, time.Now())
	if !accepted {
		return line, nil, nil
	}
	// A change of target or of the profile's transport credential opens a new
	// namespace. Old agent credentials cannot travel to that selection.
	store := where.store(scope)
	call := bridgeCredentialCall{
		route: where, store: store, session: principal.Session,
		secondary: principal.ChildID != "", childID: principal.ChildID,
	}
	if in.tool == "register" || in.tool == "resume" {
		return in.prepareLifecycle(line, call)
	}
	return in.prepareAuthenticated(line, call)
}

func (in bridgeCredentialInput) prepareAuthenticated(
	line []byte, call bridgeCredentialCall,
) ([]byte, *bridgeCredentialCall, []byte) {
	token, valid := credentialArgument(in.args, "token")
	if !valid {
		return line, nil, nil
	}
	if call.secondary {
		return in.authenticateChild(line, call, token)
	}
	record, err := call.store.change(nil)
	if err != nil {
		return nil, nil, credentialRefusal(line, "cannot read bridge credential custody", resumeBridgeHint)
	}
	switch {
	case record.Explicit[fmtNonceDigest(token)] != "":
		return line, nil, nil
	case record.Nonce == "" && token != bridgeCredentialValue:
		return line, nil, nil // pre-custody explicit mode
	case token != "" && token != bridgeCredentialValue && !sameBridgeCredential(token, record.Token):
		return nil, nil, credentialRefusal(line, "the supplied token differs from this bridge's credential",
			"omit token, or use \""+bridgeCredentialValue+"\" with a cached schema")
	case record.Token == "" || record.ResumeID != "":
		return nil, nil, credentialRefusal(line, "the bridge needs to recover its saved mailbox", resumeBridgeHint)
	}
	delete(in.args, "token")
	call.token = record.Token
	return encodeCredentialCall(line, in, call)
}

func (in bridgeCredentialInput) authenticateChild(
	line []byte, call bridgeCredentialCall, token string,
) ([]byte, *bridgeCredentialCall, []byte) {
	if token == "" || token == bridgeCredentialValue {
		return nil, nil, credentialRefusal(line, "a subagent needs its own explicit Dibs credential",
			"call register for your own agent and pass its token")
	}
	in.setCredentialSession(call.secondarySession(""))
	return encodeCredentialCall(line, in, call)
}

func credentialArgument(args map[string]any, key string) (string, bool) {
	if args[key] == nil {
		return "", true
	}
	value, ok := args[key].(string)
	return value, ok
}

func encodeCredentialCall(
	line []byte, in bridgeCredentialInput, call bridgeCredentialCall,
) ([]byte, *bridgeCredentialCall, []byte) {
	rewritten, err := json.Marshal(in.message)
	if err != nil {
		return nil, nil, credentialRefusal(line, "cannot encode the managed call", "retry the same call")
	}
	return rewritten, &call, nil
}

func configureCredentialRequest(req *http.Request, call *bridgeCredentialCall) *http.Request {
	if call == nil {
		return req
	}
	if call.token != "" {
		req.Header.Set("Authorization", "Bearer "+call.token)
	}
	if call.secondary {
		req.Header.Del("X-Dibs-Agent-Nonce")
	} else if call.nonce != "" {
		req.Header.Set("X-Dibs-Agent-Nonce", call.nonce)
	}
	return req.WithContext(context.WithValue(req.Context(), bridgeCredentialContext{}, call))
}

func credentialCallFrom(req *http.Request) *bridgeCredentialCall {
	call, _ := req.Context().Value(bridgeCredentialContext{}).(*bridgeCredentialCall)
	return call
}

func credentialFlag(args []string) bool {
	return slices.Contains(args, managedBridgeFlag)
}

func matchingCredentialReply(line, reply []byte) bool {
	return len(idOf(line)) != 0 && bytes.Equal(idOf(line), idOf(reply))
}
