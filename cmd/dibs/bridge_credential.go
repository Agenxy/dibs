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
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/paths"
)

const (
	managedBridgeEnv      = "DIBS_MANAGED_CREDENTIALS"
	bridgeCredentialValue = "use-dibs-bridge"
	resumeBridgeHint      = "call resume with nonce \"use-dibs-bridge\" to recover the session's existing mailbox"
)

type bridgeCredentialRoute struct {
	profile bridgeProfile
	origin  string
	board   string
	host    string
	digest  [sha256.Size]byte
	trust   [sha256.Size]byte
}

type joinedCredentialCache struct {
	mu    sync.Mutex
	proof bridgeCredentialRoute
}

type bridgeCredentialCall struct {
	route             bridgeCredentialRoute
	store             bridgeCredentialStore
	token             string
	priorName         string
	nonce             string
	replyNonce        string // scanned locally and never sent as a request credential
	resumeID          string
	savedAgent        string
	rejectedNonce     string
	replacement       *bridgeMailboxReplacement
	lifecycle         bool
	privateCredential bool
	secondary         bool
	nativeVerified    bool
	session           string
	childID           string
	parentAgent       string
	background        bool
	joinedCache       *joinedCredentialCache
}

type bridgeCredentialContext struct{}

type backgroundCredentialContext struct{}

// Workers carry tokens in their own protocol frames. Bind a managed token's
// frame to its original authority before the shared transport can retry it.
func fenceBackgroundCredential(ctx context.Context, token string) context.Context {
	if b, ok := ctx.Value(backgroundCredentialContext{}).(*bridgeBootstrap); ok {
		if route, ok := b.managedRoutes.Load(fmtNonceDigest(token)); ok {
			return context.WithValue(ctx, bridgeCredentialContext{}, &bridgeCredentialCall{
				route: route.(bridgeCredentialRoute), background: true,
			})
		}
	}
	return ctx
}

type bridgeCredentialInput struct {
	message map[string]any
	params  map[string]any
	args    map[string]any
	tool    string
}

func nativeClaudeCredentialScope() string {
	if !qualifiedClaudeVersion() {
		return ""
	}
	return nativeClaudeSession()
}

func nativeClaudeSession() string {
	if remoteSession || !localtransport.Supported() || !clientIs("claude") {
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
	version, _ := lastClientInfo["version"].(string)
	var major, minor, patch int
	n, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch)
	return err == nil && n == 3 &&
		(major > 2 || major == 2 && (minor > 1 || minor == 1 && patch >= 310))
}

func credentialRouteFor(route *bridgeRoute) (bridgeCredentialRoute, error) {
	profile, origin, err := route.current(false)
	if err != nil {
		return bridgeCredentialRoute{}, err
	}
	return route.credentialAuthority(profile, origin)
}

func (r *bridgeRoute) credentialAuthority(profile bridgeProfile, origin string) (bridgeCredentialRoute, error) {
	if profile.joined {
		return r.joined.verify(profile, origin)
	}
	if profile.kind != localtransport.Local {
		return bridgeCredentialRoute{}, errors.New("managed credentials require a private local or joined profile")
	}
	key, err := localSecretIn(profile.dir)
	if err != nil || key == "" {
		return bridgeCredentialRoute{}, errors.New("managed credentials require local board authority")
	}
	data, err := localtransport.ReadPrivateSingleFile(filepath.Join(profile.dir, "node_id"))
	board := strings.TrimSpace(string(data))
	if err != nil || board == "" {
		return bridgeCredentialRoute{}, errors.New("managed credentials require a verified board identity")
	}
	return bridgeCredentialRoute{profile: profile, origin: origin, board: board, digest: sha256.Sum256([]byte(key))}, nil
}

func joinedCredentialInputs(profile bridgeProfile, origin string) (bridgeCredentialRoute, error) {
	base, err := url.Parse(origin)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil {
		return bridgeCredentialRoute{}, errors.New("managed custody requires a verified HTTPS joined board")
	}
	trust, err := joinedTrustFor(profile.dir, &http.Request{URL: base})
	if err != nil {
		return bridgeCredentialRoute{}, err
	}
	key, err := readHostCredential(profile.dir)
	if err != nil {
		return bridgeCredentialRoute{}, err
	}
	return bridgeCredentialRoute{
		profile: profile, origin: origin, host: identityOnDisk(profile.dir),
		digest: sha256.Sum256([]byte(key)), trust: trust.fingerprint(),
	}, nil
}

func (c *joinedCredentialCache) verify(profile bridgeProfile, origin string) (bridgeCredentialRoute, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	inputs, err := joinedCredentialInputs(profile, origin)
	if err != nil {
		c.proof = bridgeCredentialRoute{}
		return bridgeCredentialRoute{}, err
	}
	if previous := c.proof; previous.board != "" {
		previous.board = ""
		if previous == inputs {
			return c.proof, nil
		}
	}
	c.proof = bridgeCredentialRoute{}
	client := daemonClientForProfile(profile.dir, 5*time.Second, &profile)
	board, err := verifyJoinIdentity(client, origin, inputs.host, &bridgeCredentialCall{route: inputs})
	if err != nil {
		return bridgeCredentialRoute{}, err
	}
	if current, err := joinedCredentialInputs(profile, origin); err != nil || current != inputs {
		return bridgeCredentialRoute{}, errors.New("joined board authority changed during verification")
	}
	inputs.board = board
	c.proof = inputs
	return inputs, nil
}

func (c *joinedCredentialCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.proof = bridgeCredentialRoute{}
}

func (f bridgeCredentialRoute) store(scope string) bridgeCredentialStore {
	return newBridgeCredentialStore(f.profile.dir, scope, f.board)
}

func (f bridgeCredentialRoute) activation() string {
	return fmtNonceDigest(strings.Join([]string{
		string(f.profile.kind), f.profile.dir, f.origin,
		hex.EncodeToString(f.digest[:]), hex.EncodeToString(f.trust[:]),
	}, "\x00"))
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
	return "claude-child:" + fmtNonceDigest(c.session+"\x00"+name)
}

func (r bridgeCredential) ownsRecoveryNonce(nonce string) bool {
	return sameBridgeCredential(nonce, r.Nonce) ||
		nonce != "" && r.RetiredNonceDigest == fmtNonceDigest(nonce)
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

func (b *bridgeBootstrap) prepareBridgeCredential(line []byte) ([]byte, *bridgeCredentialCall, []byte) {
	if !b.managed || methodOf(line) != "tools/call" {
		return line, nil, nil
	}
	in, ok := parseBridgeCredentialInput(line)
	if !ok {
		return line, nil, nil
	}
	key, _ := in.args[principalArgument].(string)
	if _, supplied := in.args[principalArgument]; supplied {
		delete(in.args, principalArgument)
		var err error
		line, err = json.Marshal(in.message)
		if err != nil {
			return nil, nil, credentialRefusal(line, "cannot encode call arguments", "retry the same call")
		}
	}
	scope := nativeClaudeSession()
	if scope == "" {
		return line, nil, nil
	}
	where, err := credentialRouteFor(b.route)
	if err != nil {
		return in.unverifiedRoute(line, b.route, scope)
	}
	store := where.store(scope)
	principal, valid := in.verifyPrincipal(where, scope, key)
	if !valid {
		return in.unstampedCall(line, where, store, strings.TrimPrefix(scope, "claude:"))
	}
	call := bridgeCredentialCall{
		route: where, store: store, session: principal.Session,
		secondary: principal.ChildID != "", childID: principal.ChildID,
		nativeVerified: true,
	}
	return b.prepareVerifiedCredentialCall(line, in, call)
}

func (b *bridgeBootstrap) prepareVerifiedCredentialCall(
	line []byte, in bridgeCredentialInput, call bridgeCredentialCall,
) ([]byte, *bridgeCredentialCall, []byte) {
	if !call.secondary {
		rewritten, repaired, refused := b.prepareTokenReplacement(line, in, call)
		if rewritten != nil || refused != nil {
			return rewritten, repaired, refused
		}
		if err := in.rememberEarlierExplicitCustody(call); err != nil {
			return nil, nil, custodyReadRefusal(line, err)
		}
		record, err := b.reconcileCredentialRotation(call)
		if err != nil && !errors.Is(err, errRotationUnsupported) && record.Rotation != nil {
			return nil, nil, credentialRefusal(line, "the saved credential rotation needs confirmation",
				"retry from this same verified bridge after the board answers")
		}
		if err == nil && record.Generation > 0 {
			b.rememberManagedHandoff(call.store.key, record.Token, call.route)
		}
	}
	if in.tool == "register" || in.tool == "resume" {
		return in.prepareLifecycle(line, call)
	}
	return in.prepareAuthenticated(line, call)
}

func (in bridgeCredentialInput) verifyPrincipal(
	where bridgeCredentialRoute, scope, key string,
) (principalReceipt, bool) {
	if key == "" || !qualifiedClaudeVersion() {
		return principalReceipt{}, false
	}
	session := strings.TrimPrefix(scope, "claude:")
	folder := principalDirectory(where.profile.dir)
	own := principalLane{PID: os.Getpid(), Start: bridgeStarted()}
	if !ownPrincipalLane(where.profile.dir, session) {
		return principalReceipt{}, false
	}
	return consumePrincipalReceipt(folder, session, own, in.tool, key, in.args, time.Now())
}

func (in bridgeCredentialInput) unverifiedRoute(
	line []byte, route *bridgeRoute, scope string,
) ([]byte, *bridgeCredentialCall, []byte) {
	profile, _, err := route.current(false)
	if err != nil {
		return line, nil, nil
	}
	store := newBridgeCredentialStore(profile.dir, scope, "")
	values, err := readBridgeCredentialMap(filepath.Join(profile.dir, scopedNonceStore))
	if err == nil && values[store.ownerKey] != "" &&
		(in.needsManagedAuthority() || in.tool == "register" || in.tool == "resume") {
		return nil, nil, credentialRefusal(line, "the saved mailbox's board could not be verified",
			"retry the same call when the verified board is available")
	}
	return line, nil, nil
}

func (in bridgeCredentialInput) needsManagedAuthority() bool {
	field := "token"
	if in.tool == "register" || in.tool == "resume" {
		field = "nonce"
	}
	value, ok := credentialArgument(in.args, field)
	return ok && (value == "" || value == bridgeCredentialValue)
}

func (in bridgeCredentialInput) unstampedCall(
	line []byte, route bridgeCredentialRoute, store bridgeCredentialStore, session string,
) ([]byte, *bridgeCredentialCall, []byte) {
	record, err := store.change(nil)
	if !in.needsManagedAuthority() && !in.usesManagedCredential(record) {
		return line, nil, nil
	}
	switch {
	case errors.Is(err, errCredentialBoardChanged):
		return nil, nil, credentialRefusal(line, "this session's saved mailbox belongs to a different board",
			"select the mailbox's original board and retry your call")
	case err != nil:
		return nil, nil, credentialRefusal(line, "the bridge could not read its saved mailbox",
			"retry the same call after the private credential cache is available")
	case record.Nonce == "":
		return line, nil, nil
	}
	if name, _ := in.args["name"].(string); in.tool == "register" && name != "" && name != record.Name {
		call := bridgeCredentialCall{route: route, store: store, session: session}
		return in.prepareExplicitLifecycle(line, call, record, name, "")
	}
	hint := "retry the same call after the credential hook runs"
	if record.Agent != "" {
		hint += "; if the hook is unavailable, register under a different name without a nonce, " +
			"then send(to:\"coordinator\", type:\"request\", adopt:" + strconv.Quote(record.Agent) + ")"
	}
	return nil, nil, credentialRefusal(line, "the credential hook did not run", hint)
}

// An old explicit nonce may already exist in the harness transcript when
// custody starts. Its presence in an unstamped call is no proof of which
// Claude caller is asking to use it.
func (in bridgeCredentialInput) usesManagedCredential(record bridgeCredential) bool {
	token, _ := credentialArgument(in.args, "token")
	return sameBridgeCredential(token, record.Token) || in.usesManagedRecovery(record)
}

func (in bridgeCredentialInput) usesManagedRecovery(record bridgeCredential) bool {
	nonce, _ := credentialArgument(in.args, "nonce")
	if record.ownsRecoveryNonce(nonce) {
		return true
	}
	candidates, _ := in.args["recovery_nonces"].([]any)
	for _, candidate := range candidates {
		if nonce, ok := candidate.(string); ok && record.ownsRecoveryNonce(nonce) {
			return true
		}
	}
	return false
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
	record, err := call.store.onTransport(call.route.activation())
	if err != nil {
		return nil, nil, custodyReadRefusal(line, err)
	}
	switch {
	case record.permitsExplicitToken(token):
		call.token, call.secondary = token, true
		return encodeCredentialCall(line, in, call)
	case token != "" && token != bridgeCredentialValue && !sameBridgeCredential(token, record.Token):
		return nil, nil, credentialRefusal(line, "the supplied token differs from this bridge's credential",
			"omit token, or use \""+bridgeCredentialValue+"\" with a cached schema")
	case record.NonceRejected:
		return nil, nil, rejectedMailboxRefusal(line, record)
	case record.Token == "" || record.ResumeID != "":
		return nil, nil, credentialRefusal(line, "the bridge needs to recover its saved mailbox", resumeBridgeHint)
	}
	delete(in.args, "token")
	call.token, call.priorName, call.replyNonce = record.Token, record.Name, record.Nonce
	return encodeCredentialCall(line, in, call)
}

func (r bridgeCredential) permitsExplicitToken(token string) bool {
	if r.Explicit[fmtNonceDigest(token)] != "" {
		return true
	}
	// Before confirmation, a bearer can still open its own explicit mailbox.
	return token != bridgeCredentialValue && (r.Nonce == "" || r.Agent == "" && token != "")
}

func custodyReadRefusal(line []byte, err error) []byte {
	if errors.Is(err, errCredentialBoardChanged) {
		return credentialRefusal(line, "this session's saved mailbox belongs to a different board",
			"select the mailbox's original board and retry your call")
	}
	if errors.Is(err, paths.ErrNonceScopeBusy) {
		return credentialRefusal(line, "other sessions are using this computer's credential cache; "+
			"this call was not sent to the board", "repeat exactly the same call")
	}
	return credentialRefusal(line, "cannot read this computer's credential cache; this call was not sent to the board",
		"repeat the same call once; if it is refused again, run dibs doctor")
}

func (in bridgeCredentialInput) authenticateChild(
	line []byte, call bridgeCredentialCall, token string,
) ([]byte, *bridgeCredentialCall, []byte) {
	if token == "" || token == bridgeCredentialValue {
		return nil, nil, credentialRefusal(line, "a subagent needs its own explicit Dibs credential",
			"call register for your own agent and pass its token")
	}
	record, err := call.store.change(nil)
	if err != nil {
		return nil, nil, custodyReadRefusal(line, err)
	}
	if sameBridgeCredential(token, record.Token) {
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
	if call.nativeVerified && call.childID == "" && call.session != "" && !call.route.profile.joined &&
		call.route.profile.kind == localtransport.Local && (call.lifecycle || call.secondary) {
		req.Header.Set(mcp.NativeMailboxHeader, call.session)
	}
	if call.privateCredential {
		req.Header.Set(mcp.BridgeCredentialCustodyHeader, "1")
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

// The checkout observer reads update's token from the private request
// snapshot. Its copy never goes to the harness or onto the wire.
func (c *bridgeCredentialCall) observerRequest(line []byte) []byte {
	if c == nil || c.token == "" || toolNameOf(line) != "update" {
		return line
	}
	in, ok := parseBridgeCredentialInput(line)
	if !ok {
		return line
	}
	in.args["token"] = c.token
	copy, err := json.Marshal(in.message)
	if err != nil {
		return line
	}
	return copy
}

func matchingCredentialReply(line, reply []byte) bool {
	return len(idOf(line)) != 0 && bytes.Equal(idOf(line), idOf(reply))
}
