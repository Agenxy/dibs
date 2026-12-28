// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

func TestManagedCredentialUpdateKeepsTheIndexObserverAuthenticated(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"update","arguments":{"cwd":"/fixture"}}}`)
	req, err := bridgePostRequest("http://127.0.0.1:1/mcp", "fixture", line, false)
	if err != nil {
		t.Fatal(err)
	}
	const token = "synthetic-observer-bearer"
	req = configureCredentialRequest(req, &bridgeCredentialCall{token: token})
	reply := []byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"ok\":true}"}]}}`)
	var stdout bytes.Buffer
	var observed string
	writeBridgeReply(req, line, reply, "", &syncWriter{w: bufio.NewWriter(&stdout)}, func(sent, _ []byte) {
		observed = argIn(sent, "token")
	})
	if observed != token || bytes.Contains(stdout.Bytes(), []byte(token)) {
		t.Fatal("managed update lost its private observer credential or exposed it to the caller")
	}
}

func TestManagedCredentialStdioPreservesOwnMailboxAndExplicitChild(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	for _, method := range []string{"server/discover", "initialize"} {
		t.Run(method, func(t *testing.T) { proveManagedCredentialStdio(t, method) })
	}
}

func proveManagedCredentialStdio(t *testing.T, method string) {
	t.Helper()
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	info := map[string]any{"name": "claude-code", "version": "2.1.353"}
	params := map[string]any{"protocolVersion": "2025-11-25", "clientInfo": info}
	if method == "server/discover" {
		params = map[string]any{"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion": "2026-07-28",
			"io.modelcontextprotocol/clientInfo":      info,
		}}
	}
	assertCustodyOpening(t, f.exchange(method, params), true)
	assertCustodyCatalog(t, f.exchange("tools/list", nil), true)
	dir := principalDirectory(f.dir)
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("the actual bridge did not qualify its private native lane", err)
	}
	receipt := func(tool string, child bool, args map[string]any) map[string]any {
		t.Helper()
		lane, ok := readPrincipalLane(filepath.Join(dir, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
		if !ok {
			t.Fatal("fixture could not verify the published native lane")
		}
		wire := stampPrincipalInput(dir, recoveryFixtureThread, lane, tool, childID(child), args, time.Now())
		var hook struct {
			Specific struct {
				Input map[string]any `json:"updatedInput"`
			} `json:"hookSpecificOutput"`
		}
		if json.Unmarshal(wire, &hook) != nil || hook.Specific.Input[principalArgument] == nil {
			t.Fatal("the actual receipt issuer did not stamp the call")
		}
		return hook.Specific.Input
	}
	parent := f.call("register", receipt("register", false, map[string]any{"name": "fixture-parent"}))
	if parent["agent_id"] == nil || parent["credential_mode"] != "bridge" || parent["token"] != nil || parent["nonce"] != nil {
		t.Fatal("managed registration failed or disclosed credentials")
	}
	read := receipt("check_in", false, map[string]any{"token": bridgeCredentialValue})
	assertCustodyCall(t, f.call("check_in", read), true)
	assertCustodyCall(t, f.call("check_in", read), false) // identical receipt was already consumed
	assertCustodyCall(t, f.call("check_in", receipt("check_in", true, map[string]any{})), false)
	assertCustodyCall(t, f.call("check_in", receipt("check_in", false, map[string]any{"token": "stale-fixture-value"})), false)

	child := f.call("register", receipt("register", true, map[string]any{"name": "fixture-child", "kind": "ephemeral"}))
	if child["token"] == nil || child["agent_id"] == parent["agent_id"] || child["credential_mode"] == "bridge" {
		rpc, _ := child["rpc_error"].(map[string]any)
		data, _ := rpc["data"].(map[string]any)
		t.Fatalf("explicit child registration failed (tool code=%v RPC code=%v detail=%v; token present=%v, same ID=%v)",
			child["code"], rpc["code"], data["code"], child["token"] != nil, child["agent_id"] == parent["agent_id"])
	}
	assertCustodyCall(t, f.call("check_in", map[string]any{"token": child["token"]}), true)
	got := f.call("resume", receipt("resume", false, map[string]any{"nonce": bridgeCredentialValue}))
	if got["agent_id"] != parent["agent_id"] || got["credential_mode"] != "bridge" || got["token"] != nil {
		t.Fatal("bridge recovery lost the parent mailbox or exposed its new token")
	}
	assertCustodyCall(t, f.call("check_in", receipt("check_in", false, map[string]any{})), true)

	saved, err := localtransport.ReadPrivateSingleFile(filepath.Join(f.dir, scopedNonceStore))
	if err != nil || !bytes.Contains(saved, []byte("credential:v1:")) {
		t.Fatal("the managed identity was not persisted to the private scoped store")
	}
}

func TestManagedCredentialUnqualifiedOpeningKeepsExplicitRegistration(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.219"},
	})
	assertCustodyOpening(t, f.exchange("server/discover", nil), false)
	assertCustodyCatalog(t, f.exchange("tools/list", nil), false)
	saved := f.call("register", map[string]any{"name": "legacy-explicit", "nonce": "fixture-explicit-recovery"})
	if saved["agent_id"] == nil || saved["token"] == nil || saved["credential_mode"] == "bridge" {
		t.Fatal("unqualified native registration stopped using explicit credentials")
	}
}

func TestManagedCredentialOpeningKeepsExplicitRecoveryNonce(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	const name, nonce = "explicit-recovery-worker", "fixture-explicit-recovery"
	saved := f.direct(t, "register", map[string]any{"name": name, "nonce": nonce})
	assertCustodyOpening(t, f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.310"},
	}), true)
	recovered := custodyFixtureCall(t, f, "register", map[string]any{"name": name, "nonce": nonce})
	if saved["agent_id"] == nil || recovered["agent_id"] != saved["agent_id"] ||
		recovered["token"] == nil || recovered["credential_mode"] == "bridge" {
		t.Fatal("qualified bridge did not retain explicit nonce recovery")
	}
}

func assertCustodyOpening(t *testing.T, wire []byte, managed bool) {
	t.Helper()
	var env struct {
		Result struct {
			Instructions string
		}
	}
	if err := json.Unmarshal(wire, &env); err != nil {
		t.Fatal(err)
	}
	instructions := env.Result.Instructions
	qualified := strings.Contains(instructions, "Omit nonce") &&
		strings.Contains(instructions, "Omit token only if register or resume answered credential_mode bridge")
	explicit := strings.Contains(instructions, "pid, nonce") &&
		strings.Contains(instructions, "Keep the token and nonce")
	if qualified != managed || explicit == managed {
		t.Fatal("opening instructions do not match the session’s credential mode")
	}
}

func assertCustodyCatalog(t *testing.T, wire []byte, managed bool) {
	t.Helper()
	var env struct {
		Result struct {
			Tools []struct {
				Name, Description string
				InputSchema       struct {
					Required   []string
					Properties map[string]struct{ Description string }
				}
			}
		}
	}
	if err := json.Unmarshal(wire, &env); err != nil {
		t.Fatal(err)
	}
	var register, checkIn bool
	for _, tool := range env.Result.Tools {
		switch tool.Name {
		case "register":
			register = strings.Contains(tool.Description, "Omit nonce") == managed &&
				strings.Contains(tool.InputSchema.Properties["nonce"].Description, "Omit for your bridge-managed mailbox") == managed
		case "check_in":
			checkIn = slices.Contains(tool.InputSchema.Required, "token") != managed
		}
	}
	if !register || !checkIn {
		t.Fatal("first catalog did not advertise the correct register and check-in credentials")
	}
}

func assertCustodyCall(t *testing.T, got map[string]any, wantOK bool) {
	t.Helper()
	ok := got["rpc_error"] == nil && got["code"] == nil
	if ok != wantOK {
		t.Fatalf("managed call accepted=%v, expected %v", ok, wantOK)
	}
}

func childID(child bool) string {
	if child {
		return "fixture-subagent"
	}
	return ""
}

func TestPrincipalReceiptRequiresTheExactLiveLaneToolAndInput(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	dir := t.TempDir()
	now := time.Now()
	lane := principalLane{PID: 42, Start: "fixture"}
	const session = recoveryFixtureThread
	args := map[string]any{"text": "synthetic-call", principalArgument: "model-supplied"}
	wire := stampPrincipalInput(dir, session, lane, "declare", "child-test", args, now)
	if len(wire) == 0 || args[principalArgument] == "model-supplied" {
		t.Fatal("hook did not replace the caller's proposed receipt")
	}
	key := args[principalArgument].(string)
	delete(args, principalArgument)
	otherLane := principalLane{PID: 43, Start: "fixture"}
	if _, ok := consumePrincipalReceipt(dir, session, otherLane, "declare", key, args, now); ok {
		t.Fatal("another bridge accepted the receipt")
	}
	if _, ok := consumePrincipalReceipt(dir, session, lane, "send", key, args, now); ok {
		t.Fatal("a different tool accepted the receipt")
	}
	if _, ok := consumePrincipalReceipt(dir, session, lane, "declare", key, map[string]any{"text": "changed"}, now); ok {
		t.Fatal("mutated input accepted the receipt")
	}
	if _, ok := consumePrincipalReceipt(dir, session, lane, "declare", key, args, now.Add(principalLifetime)); ok {
		t.Fatal("an expired receipt was accepted")
	}
	receipt, ok := consumePrincipalReceipt(dir, session, lane, "declare", key, args, now)
	if !ok || receipt.ChildID != "child-test" {
		t.Fatal("the valid receipt did not identify the child")
	}
	if _, ok := consumePrincipalReceipt(dir, session, lane, "declare", key, args, now); ok {
		t.Fatal("a used receipt was accepted again")
	}
}

func TestCredentialHandoffOnlyCarriesManagedReferences(t *testing.T) {
	const opaque, fakeToken, explicit = "binding-reference", "synthetic-managed-token", "synthetic-explicit-token"
	state := bridgeState{
		WakeToken: fakeToken,
		WakeStreams: []wakeHandoff{
			{Key: "managed", Token: fakeToken, Since: 123},
			{Key: "explicit", Token: explicit, Since: 345},
		},
		Shipments: []shipHandoff{{Root: "/scratch", Token: fakeToken}},
	}
	state.removeManagedTokens(map[string]string{fmtNonceDigest(fakeToken): opaque})
	wire, err := json.Marshal(state)
	if err != nil || bytes.Contains(wire, []byte(fakeToken)) {
		t.Fatal("exec state carried a managed credential")
	}
	state.restoreManagedTokens("different-scope", fakeToken)
	if state.WakeStreams[0].Token != "" {
		t.Fatal("an unrelated binding restored the managed watcher")
	}
	state.restoreManagedTokens(opaque, fakeToken)
	if state.WakeStreams[0].Token != fakeToken || state.WakeStreams[0].Since != 123 ||
		state.WakeStreams[1].Token != explicit || state.Shipments[0].Token != fakeToken {
		t.Fatal("the verified binding did not restore all its subscriptions")
	}
}

func TestManagedRegistrationKeepsAStoredScopedMailbox(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	project := t.TempDir()
	const name, fixtureNonce = "existing-worker", "fixture-recovery-only"
	prior := f.direct(t, "register", map[string]any{"name": name, "nonce": fixtureNonce, "cwd": project})
	if prior["agent_id"] == nil {
		t.Fatal("the direct client did not create the existing mailbox")
	}
	scope := nonceCacheName(name, "harness-session:"+recoveryFixtureThread)
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, map[string]string{
		canonicalNonceKey(project, scope): fixtureNonce,
	})
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "claude-code", "version": "2.1.310"},
	})
	folder := principalDirectory(f.dir)
	lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
	if !ok {
		t.Fatal("the actual bridge did not qualify a native lane")
	}
	args := map[string]any{"name": name, "cwd": project}
	if len(stampPrincipalInput(folder, recoveryFixtureThread, lane, "register", "", args, time.Now())) == 0 {
		t.Fatal("could not stamp the registered lane")
	}
	saved := f.call("register", args)
	if saved["agent_id"] != prior["agent_id"] || saved["credential_mode"] != "bridge" || saved["token"] != nil {
		t.Fatal("legacy scoped recovery did not keep the exact mailbox in managed mode")
	}
	checkIn := map[string]any{}
	if len(stampPrincipalInput(folder, recoveryFixtureThread, lane, "check_in", "", checkIn, time.Now())) == 0 {
		t.Fatal("could not stamp the verified check-in")
	}
	if got := f.call("check_in", checkIn); got["ok"] != true {
		t.Fatal("the qualified bridge could not use its committed credentials")
	}
	retained, err := readBridgeCredentialMap(filepath.Join(f.dir, scopedNonceStore))
	if err != nil || retained[canonicalNonceKey(project, scope)] != fixtureNonce {
		t.Fatal("managed registration did not preserve the nonce-only client's entry")
	}
	rotated := f.direct(t, "inbox", map[string]any{"token": prior["token"]})
	if rotated["code"] != "E_BAD_TOKEN" {
		t.Fatal("the qualified adoption did not revoke its previously explicit token")
	}
	found := false
	for _, value := range retained {
		var credential struct {
			Agent      string
			Token      string
			Nonce      string
			Generation uint64
		}
		if json.Unmarshal([]byte(value), &credential) == nil && credential.Agent == prior["agent_id"] {
			found = true
			if credential.Generation != 1 || credential.Nonce == fixtureNonce || credential.Token == prior["token"] {
				t.Fatal("the private store did not commit the replacement")
			}
		}
	}
	if !found {
		t.Fatal("the exact mailbox lost its private credential record")
	}
	resume := f.call("resume", map[string]any{"nonce": fixtureNonce, "resume_id": "explicit-transcript-fixture"})
	if resume["rpc_error"] == nil || resume["token"] != nil {
		t.Fatal("unstamped call could recover the managed mailbox with its prior explicit nonce")
	}
	fork := f.call("register", map[string]any{"name": name, "recovery_nonces": []string{fixtureNonce, "another-fixture-nonce"}})
	if fork["rpc_error"] == nil || fork["token"] != nil {
		t.Fatal("unstamped recovery candidates exposed the managed mailbox")
	}
	proveRotatedBridgeAcceptsRememberedCredentials(t, f, folder, lane, name, fixtureNonce, prior)
}

func proveRotatedBridgeAcceptsRememberedCredentials(
	t *testing.T, f *recoveryStdio, folder string, lane principalLane, name, nonce string, prior map[string]any,
) {
	t.Helper()
	verified := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		if len(stampPrincipalInput(folder, recoveryFixtureThread, lane, tool, "", args, time.Now())) == 0 {
			t.Fatal("could not stamp the rotated session's call")
		}
		return f.call(tool, args)
	}
	staleToken := verified("check_in", map[string]any{"token": prior["token"]})
	hint, err := json.Marshal(staleToken)
	if err != nil || staleToken["rpc_error"] == nil || !bytes.Contains(hint, []byte("omit token")) ||
		bytes.Contains(hint, []byte("E_BAD_TOKEN")) {
		t.Fatal("a rotated session with a remembered token did not receive the omit-token hint")
	}
	for _, test := range []struct {
		tool string
		args map[string]any
	}{
		{"register", map[string]any{"name": name, "nonce": nonce}},
		{"resume", map[string]any{"nonce": nonce}},
	} {
		result := verified(test.tool, test.args)
		if result["agent_id"] != prior["agent_id"] || result["credential_mode"] != "bridge" ||
			result["token"] != nil || result["nonce"] != nil {
			t.Fatalf("%s with the retired nonce did not preserve the rotated mailbox", test.tool)
		}
	}
}
