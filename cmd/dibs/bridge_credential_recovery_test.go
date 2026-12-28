// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostauth"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/procexec"
)

func custodyFixtureCall(t *testing.T, f *recoveryStdio, tool string, args map[string]any) map[string]any {
	t.Helper()
	return custodySessionCall(t, f, recoveryFixtureThread, tool, args)
}

func custodySessionCall(t *testing.T, f *recoveryStdio, session, tool string, args map[string]any) map[string]any {
	t.Helper()
	folder := principalDirectory(f.dir)
	lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+session), session)
	if !ok || len(stampPrincipalInput(folder, session, lane, tool, "", args, time.Now())) == 0 {
		t.Fatal("could not prove native caller")
	}
	return f.call(tool, args)
}

func newCustodyFixture(t *testing.T, version string) (*recoveryStdio, string) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": version},
	})
	first := custodyFixtureCall(t, f, "register", map[string]any{"name": "old-worker"})
	id, ok := first["agent_id"].(string)
	if !ok || id == "" || first["credential_mode"] != "bridge" || first["token"] != nil {
		t.Fatal("fixture did not establish the managed mailbox")
	}
	return f, id
}

func TestUnstampedFallbackUsesExistingCoordinatorAdoption(t *testing.T) {
	f, old := newCustodyFixture(t, "2.2.0")
	for _, tool := range []string{"register", "check_in", "resume"} {
		got := f.call(tool, map[string]any{"name": "old-worker"})
		if got["rpc_error"] == nil || got["token"] != nil {
			t.Fatalf("unstamped %s reached the managed identity", tool)
		}
		if !strings.Contains(string(marshalFixtureResult(t, got["rpc_error"])), old) {
			t.Fatalf("unstamped %s omitted the recoverable mailbox id", tool)
		}
	}
	explicit := f.call("register", map[string]any{"name": "replacement-worker"})
	if explicit["agent_id"] == old || explicit["token"] == nil {
		t.Fatal("unstamped replacement did not create its own explicit mailbox")
	}
	lead := f.direct(t, "register", map[string]any{"name": "coordinator-fixture", "nonce": "coordinator-only-fixture"})
	if _, err := f.eng.Do(t.Context(), &core.Op{
		Kind: core.OpGrantRole, To: "coordinator-fixture",
		Mode: core.RoleCoordinator,
	}); err != nil {
		t.Fatal(err)
	}
	checkInArgs := map[string]any{"token": lead["token"]}
	assertCustodyCall(t, f.direct(t, "check_in", checkInArgs), true)
	const mailBody = "synthetic mail retained in the old mailbox"
	oldMail := f.direct(t, "send", map[string]any{"token": lead["token"], "to": old, "type": "notify", "body": mailBody})
	moved := approveCustodyAdoption(t, f, old, explicit["token"], lead["token"])
	if moved["state"] != "approved" || moved["messages"] != float64(1) {
		t.Fatal("coordinator did not approve moving the saved mail")
	}
	inbox := f.call("inbox", map[string]any{"token": explicit["token"]})
	expectAdoptionCheckInHint(t, string(marshalFixtureResult(t, inbox["agent_updates"])))
	read := f.call("read_mail", map[string]any{"token": explicit["token"], "msg_serial": oldMail["msg_serial"]})
	if !strings.Contains(string(marshalFixtureResult(t, read)), mailBody) {
		t.Fatal("replacement's explicit credential cannot read the adopted mail")
	}
}

func approveCustodyAdoption(t *testing.T, f *recoveryStdio, old string, heirToken, leadToken any) map[string]any {
	t.Helper()
	heirCall := func(tool string, args map[string]any) map[string]any {
		if heirToken == nil {
			return custodyFixtureCall(t, f, tool, args)
		}
		args["token"] = heirToken
		return f.call(tool, args)
	}
	assertCustodyCall(t, heirCall("check_in", map[string]any{}), true)
	request := heirCall("send", map[string]any{
		"to": "coordinator", "type": "request",
		"adopt": old, "body": "Recover synthetic mailbox",
	})
	assertCustodyCall(t, request, true)
	expectAdoptionCheckInHint(t, request["note"])
	if _, err := f.eng.Do(t.Context(), &core.Op{Kind: core.OpSweep, StaleAgents: []string{old}}); err != nil {
		t.Fatal(err)
	}
	answer := f.direct(t, "respond", map[string]any{
		"token": leadToken, "msg_serial": request["msg_serial"],
		"disposition": "approve",
	})
	assertCustodyCall(t, answer, true)
	expectAdoptionCheckInHint(t, answer["adopt_note"])
	return answer
}

func expectAdoptionCheckInHint(t *testing.T, value any) {
	t.Helper()
	hint, _ := value.(string)
	for _, part := range []string{"replacement session", "check_in()", "before Dibs can wake"} {
		if !strings.Contains(hint, part) {
			t.Errorf("adoption reply omitted its wake prerequisite %q: %q", part, hint)
		}
	}
}

func marshalFixtureResult(t *testing.T, result any) []byte {
	t.Helper()
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCustodyResumesSameMailboxAcrossVerifiedTransportChanges(t *testing.T) {
	f, id := newCustodyFixture(t, "2.1.310")
	original, err := os.ReadFile(filepath.Join(f.dir, "dibs.toml"))
	if err != nil {
		t.Fatal(err)
	}
	key := newCustodyHostCredential(t)
	var accepted atomic.Value
	accepted.Store(key)
	var board atomic.Value
	board.Store("recovery-host")
	var refuseAuthority atomic.Bool
	var identityRequests atomic.Int32
	daemon := mcp.New(f.eng)
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuseAuthority.Load() || r.Header.Get(hostauth.Header) != accepted.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == hostauth.IdentityPath {
			identityRequests.Add(1)
			_ = json.NewEncoder(w).Encode(hostauth.Identity{HostID: "fixture-host", NodeID: board.Load().(string)})
			return
		}
		daemon.ServeHTTP(w, r)
	}))
	t.Cleanup(hub.Close)
	trustDiagnosticServer(t, f.dir, hub)
	if err := os.Remove(filepath.Join(f.dir, "node_id")); err != nil {
		t.Fatal(err)
	}
	writeJoinFixture(t, filepath.Join(f.dir, "host_id"), "fixture-host\n")
	writeJoinFixture(t, filepath.Join(f.dir, hostauth.File), key)
	writeJoinFixture(t, filepath.Join(f.dir, joinedHostMode), "joined-host\n")
	writeJoinFixture(t, filepath.Join(f.dir, "dibs.toml"),
		"addr = "+strconv.Quote(strings.TrimPrefix(hub.URL, "https://"))+"\nclient_transport = \"https\"\n")
	assertCustodyResumes(t, f, id)
	for range 4 {
		assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{}), true)
	}
	assertIdentityRequests(t, &identityRequests, 1)

	// A refusal on the existing connection invalidates the cached authority
	// even when the URL, host credential and TLS pin have stayed the same.
	refuseAuthority.Store(true)
	assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{}), false)
	refuseAuthority.Store(false)
	board.Store("different-fixture-board")
	refused := custodyFixtureCall(t, f, "resume", map[string]any{"nonce": bridgeCredentialValue})
	if refused["token"] != nil || !strings.Contains(
		string(marshalFixtureResult(t, refused["rpc_error"])), "select the mailbox's original board") {
		t.Fatal("a verified but different board did not produce the original-board hint")
	}
	assertIdentityRequests(t, &identityRequests, 2)
	board.Store("recovery-host")

	// The daemon allows one resume per mailbox per ten seconds.
	time.Sleep(10 * time.Second)
	replacement := newCustodyHostCredential(t)
	accepted.Store(replacement)
	writeJoinFixture(t, filepath.Join(f.dir, hostauth.File), replacement)
	assertCustodyResumes(t, f, id)
	assertIdentityRequests(t, &identityRequests, 3)

	trustDiagnosticServer(t, f.dir, hub)
	f.exchange("tools/list", nil)
	assertIdentityRequests(t, &identityRequests, 4)

	time.Sleep(10 * time.Second)
	if err := os.Remove(filepath.Join(f.dir, joinedHostMode)); err != nil {
		t.Fatal(err)
	}
	writeJoinFixture(t, filepath.Join(f.dir, "node_id"), "recovery-host\n")
	writeJoinFixture(t, filepath.Join(f.dir, "dibs.toml"), string(original))
	assertCustodyResumes(t, f, id)
}

func assertIdentityRequests(t *testing.T, requests *atomic.Int32, want int32) {
	t.Helper()
	if got := requests.Load(); got != want {
		t.Fatalf("joined identity requests = %d, want %d", got, want)
	}
}

func newCustodyHostCredential(t *testing.T) string {
	t.Helper()
	key, _, err := hostauth.New()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func assertCustodyResumes(t *testing.T, f *recoveryStdio, id string) {
	t.Helper()
	assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{}), false)
	r := custodyFixtureCall(t, f, "resume", map[string]any{"nonce": bridgeCredentialValue})
	if r["agent_id"] != id || r["credential_mode"] != "bridge" || r["token"] != nil {
		t.Fatalf("transport change did not preserve managed custody: RPC error %v, tool error code %v, same mailbox %t, explicit token %t",
			r["rpc_error"], r["code"], r["agent_id"] == id, r["token"] != nil)
	}
	assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{}), true)
}

func TestManagedCredentialLaneFollowsNativeSidecarAcrossTurns(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	path := writeCustodySession(t, f.dir, recoveryFixtureThread)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "claude-code", "version": "2.1.310"},
	})
	if _, err := os.Stat(principalDirectory(f.dir)); !os.IsNotExist(err) {
		t.Fatal("lane published without timely native ancestry evidence")
	}
	first := recoverLaneAfterSidecar(t, f, recoveryFixtureThread, "first-session")

	// /clear publishes a new UUID under the same harness PID. The old
	// marker stays on disk, but stops proving the current caller.
	const afterClear = "01a10520-0000-7000-8000-000000000011"
	second := recoverLaneAfterSidecar(t, f, afterClear, "new-session")
	if first == second {
		t.Fatal("clearing a session reused the original mailbox")
	}
	// Compaction leaves the UUID alone and drops model-side context. The
	// bridge credential still works with no remembered caller argument.
	assertCustodyCall(t, custodySessionCall(t, f, afterClear, "check_in", map[string]any{}), true)

	// Selecting the saved session again republishes its lane and recovers
	// its own agent through the existing resume call.
	writeCustodySession(t, f.dir, recoveryFixtureThread)
	f.exchange("tools/list", nil)
	recovered := custodyFixtureCall(t, f, "resume", map[string]any{"nonce": bridgeCredentialValue})
	if recovered["agent_id"] != first || recovered["token"] != nil {
		t.Fatal("the restored session did not resume its own managed mailbox")
	}

	stampLargeBlobInput(t, f)
}

func recoverLaneAfterSidecar(t *testing.T, f *recoveryStdio, session, name string) string {
	t.Helper()
	writeCustodySession(t, f.dir, session)
	f.exchange("tools/list", nil)
	saved := custodySessionCall(t, f, session, "register", map[string]any{"name": name})
	id, _ := saved["agent_id"].(string)
	if id == "" || saved["credential_mode"] != "bridge" || saved["token"] != nil {
		t.Fatal("the late or replaced sidecar did not establish its native lane")
	}
	return id
}

func stampLargeBlobInput(t *testing.T, f *recoveryStdio) {
	t.Helper()
	data := strings.Repeat("A", (1<<20)+1024)
	input := marshalFixtureResult(t, map[string]any{
		"hook_event_name": "PreToolUse", "session_id": recoveryFixtureThread,
		"tool_name":  "mcp__plugin_dibs_dibs__put_blob",
		"tool_input": map[string]any{"data": data},
	})
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestIdentityRecoveryBridgeProcess$")
	cmd.Env = append(os.Environ(), "DIBS_TEST_CREDENTIAL_HOOK=1", "DIBS_DIR="+f.dir)
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	var hook struct {
		Output struct {
			Input map[string]any `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err != nil || json.Unmarshal(out, &hook) != nil ||
		hook.Output.Input[principalArgument] == nil || hook.Output.Input["data"] != data {
		t.Fatal("native hook did not stamp and preserve a blob input over one MiB")
	}
}

func TestManagedCredentialBackgroundDeliveryUsesVerifiedBoard(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", "")
	t.Setenv(clientTransportEnv, "")
	t.Setenv(boardPeerEnv, "")
	var calls atomic.Int32
	daemon := newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"contents":[{"text":"fixture notice"}],"content":[{"type":"text","text":"{\"ok\":true}"}]}}`))
	}))
	writeJoinFixture(t, filepath.Join(dir, "dibs.toml"), "addr = "+strconv.Quote(strings.TrimPrefix(daemon.URL, "http://"))+"\n")
	writeJoinFixture(t, filepath.Join(dir, "local.secret"), "synthetic-background-local-secret")
	node := filepath.Join(dir, "node_id")
	writeJoinFixture(t, node, "original-fixture-board\n")
	route, err := newBridgeRoute()
	if err != nil {
		t.Fatal(err)
	}
	verified, err := credentialRouteFor(route)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := &bridgeBootstrap{}
	const token = "synthetic-managed-background"
	bootstrap.rememberManagedHandoff("fixture-custody", token, verified)
	ctx := context.WithValue(t.Context(), backgroundCredentialContext{}, bootstrap)
	client := bridgeDaemonClient(route, time.Second)
	t.Cleanup(client.CloseIdleConnections)
	source := wakeDigestSource{
		token: token, url: daemon.URL + "/mcp",
		secret: "synthetic-background-marker", client: client, worker: ctx,
	}
	if notice, err := source.read(); err != nil || calls.Load() != 1 || notice != "fixture notice" {
		t.Fatalf("verified route did not receive the wake digest request: %v", err)
	}
	if err := postBridgeSurface(ctx, client, source.url, source.secret, token, "fixture"); err != nil ||
		calls.Load() != 2 {
		t.Fatalf("verified route did not receive the surface update: %v", err)
	}

	writeJoinFixture(t, node, "another-fixture-board\n")
	if _, err := source.read(); err == nil || calls.Load() != 2 {
		t.Fatal("wake digest sent the managed credential after the board changed")
	}
	if err := postBridgeSurface(ctx, client, source.url, source.secret, token, "fixture"); err == nil ||
		calls.Load() != 2 {
		t.Fatal("surface completion sent the managed credential after the board changed")
	}
}
