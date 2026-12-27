// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mcp

import (
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func seatView(t *testing.T, srv *httptest.Server, version string, token, agent any) map[string]any {
	t.Helper()
	return toolCallOn(t, srv, version, "seat_status", map[string]any{"token": token, "agent": agent})
}

func assertSeatHold(t *testing.T, view map[string]any, id any, method string, generation int) {
	t.Helper()
	created, createdOK := view["created_serial"].(float64)
	opened, openedOK := view["last_opened_serial"].(float64)
	if view["agent_id"] != id || view["last_opened_by"] != method ||
		view["generation"] != float64(generation) || !createdOK || created <= 0 || !openedOK {
		t.Fatalf("seat hold fields: %v, want agent %v, method %s, generation %d", view, id, method, generation)
	}
	if generation == 0 && opened != 0 || generation > 0 && opened < created {
		t.Fatalf("invalid opening serial for generation %d: %v", generation, view)
	}
}

func assertSeatReplay(t *testing.T, before, after map[string]any) {
	t.Helper()
	if !maps.Equal(before, after) {
		t.Fatalf("seat status changed across replay: %v → %v", before, after)
	}
}

func TestSeatStatusTracksOrdinaryOpenings(t *testing.T) {
	for _, version := range []string{"2026-07-28", "2025-11-25"} {
		t.Run(version, func(t *testing.T) {
			dir := t.TempDir()
			srv, eng, stop := restartableQueueServer(t, dir)
			call := func(name string, args map[string]any) map[string]any {
				return toolCallOn(t, srv, version, name, args)
			}
			observer := call("register", map[string]any{"name": "seat-observer"})["token"]
			args := map[string]any{"name": "seat-holder", "nonce": "seat-fixture-secret", "session_id": "seat-fixture-thread"}
			reg := call("register", args)
			id, token := reg["agent_id"], reg["token"]
			if observer == nil || id == nil || token == nil {
				t.Fatal("fixture registration failed")
			}
			before := seatView(t, srv, version, observer, "seat-holder")
			assertSeatHold(t, before, id, "register", 1)
			if before["created_serial"] != reg["serial"] || before["last_opened_serial"] != reg["serial"] ||
				before["session_route"] != "closed" {
				t.Fatalf("incorrect initial seat record: %v", before)
			}
			for _, key := range []string{"token", "nonce", "session_id", "session"} {
				if _, exists := before[key]; exists {
					t.Errorf("seat status exposed %q", key)
				}
			}
			for _, secret := range []string{args["nonce"].(string), args["session_id"].(string), token.(string)} {
				if mentions(before, secret) {
					t.Error("seat status exposed fixture credentials or session")
				}
			}
			if got := seatView(t, srv, version, "unknown-token", id); got["code"] != "E_BAD_TOKEN" {
				t.Fatalf("read did not require authentication: %v", got)
			}
			if got := seatView(t, srv, version, observer, "missing-seat"); got["code"] == nil || got["hint"] == nil {
				t.Fatalf("missing seat did not return a corrective error: %v", got)
			}
			if retry := call("register", args); retry["token"] != token {
				t.Fatal("setup register retry unexpectedly changed the token")
			}
			assertSeatReplay(t, before, seatView(t, srv, version, observer, id))
			stale := func() {
				t.Helper()
				change, err := eng.Do(t.Context(), &core.Op{Kind: core.OpSweep, StaleAgents: []string{id.(string)}})
				if err != nil || change["error"] != nil {
					t.Fatalf("fixture sweep failed: %v %v", change, err)
				}
			}
			stale()
			reopened := call("register", args)
			if reopened["agent_id"] != id || reopened["token"] == nil || reopened["token"] == token {
				t.Fatal("fixture did not open the original seat by nonce")
			}
			byNonce := seatView(t, srv, version, observer, id)
			assertSeatHold(t, byNonce, id, "nonce", 2)
			if byNonce["last_opened_serial"] != reopened["serial"] {
				t.Fatalf("nonce opening serial is not the registration serial: %v", byNonce)
			}
			stale()
			resume := call("resume", map[string]any{"nonce": args["nonce"], "resume_id": "seat-new-attempt"})
			if resume["agent_id"] != id || resume["token"] == nil || resume["token"] == reopened["token"] {
				t.Fatal("fixture did not resume the original seat")
			}
			after := seatView(t, srv, version, observer, id)
			assertSeatHold(t, after, id, "resume", 3)
			if after["last_opened_serial"] != resume["serial"] || after["created_serial"] != before["created_serial"] {
				t.Fatalf("incorrect resumed serials: %v", after)
			}
			stop()
			srv, _, _ = restartableQueueServer(t, dir)
			assertSeatReplay(t, after, seatView(t, srv, version, observer, id))
		})
	}
}

func TestSeatStatusClosesSessionRouteOnceAndKeepsNonceRecovery(t *testing.T) {
	const version = "2026-07-28"
	dir := t.TempDir()
	srv, _, stop := restartableQueueServer(t, dir)
	call := func(name string, args map[string]any) map[string]any {
		return toolCallOn(t, srv, version, name, args)
	}
	args := map[string]any{"name": "seat-session", "session_id": "fixture-held-thread"}
	observer := call("register", map[string]any{"name": "seat-observer"})["token"]
	reg := call("register", args)
	id, nonce := reg["agent_id"], reg["nonce"]
	if observer == nil || id == nil || nonce == nil {
		t.Fatal("fixture did not get a generated nonce")
	}
	before := seatView(t, srv, version, observer, id)
	if before["session_route"] != "open" {
		t.Fatalf("the generated seat should report an open session route: %v", before)
	}
	reattached := call("register", args)
	token := reattached["token"]
	if reattached["agent_id"] != id || token == nil || token == reg["token"] {
		t.Fatal("fixture did not reattach by session")
	}
	bySession := seatView(t, srv, version, observer, id)
	assertSeatHold(t, bySession, id, "session_id", 2)
	if bySession["last_opened_serial"] != reattached["serial"] {
		t.Fatalf("wrong reattachment serial: %v", bySession)
	}
	call("check_in", map[string]any{"token": token})
	for _, value := range []bool{true, true, false} {
		if got := call("update", map[string]any{"token": token, "close_session_route": value}); got["ok"] != true {
			t.Fatalf("update failed: %v", got)
		}
	}
	closed := seatView(t, srv, version, observer, id)
	assertSeatHold(t, closed, id, "session_id", 2)
	if closed["session_route"] != "closed" || closed["last_opened_serial"] != bySession["last_opened_serial"] {
		t.Fatalf("closing failed or counted as reopening: %v", closed)
	}
	stop()
	compactSeatFence(t, dir)
	srv, _, _ = restartableQueueServer(t, dir)
	assertSeatReplay(t, closed, seatView(t, srv, version, observer, id))
	if got := call("register", args); got["agent_id"] == id {
		t.Fatal("the closed seat could still be opened without its nonce")
	}
	got := call("register", map[string]any{"name": args["name"], "nonce": nonce})
	if got["agent_id"] != id || got["token"] == nil {
		t.Fatal("closing the session route broke recovery with the saved nonce")
	}
}

func TestSeatStatusFencesTheFirstOpeningBeforeAppend(t *testing.T) {
	dir := t.TempDir()
	srv, _, stop := restartableQueueServer(t, dir)
	registered := toolCall(t, srv, "register", map[string]any{"name": "first-opening", "nonce": "opening-fixture-nonce"})
	if registered["token"] == nil {
		t.Fatal("fixture did not record the first opening")
	}
	stop()
	path := filepath.Join(dir, "ledger.jsonl")
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.OpenReadOnly(path, "fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState("fixture", core.DefaultLimits())
	var fence, opening uint64
	journal.OnRecord = func(serial uint64, kind, _ string) {
		if kind == core.OpRequireV24Features && slices.Contains(state.RequiredFeatures, core.FeatureSeatHold) {
			fence = serial
		}
		if kind == core.OpRegister {
			opening = serial
		}
	}
	_, replayErr := journal.Replay(state)
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if replayErr != nil || fence == 0 || opening <= fence || float64(opening) != registered["serial"] {
		t.Fatalf("reader marker must precede the recorded opening: fence %d, opening %d, replay %v", fence, opening, replayErr)
	}
	compactSeatFence(t, dir)
}

func compactSeatFence(t *testing.T, dir string) {
	t.Helper()
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := journal.Close(); err != nil {
			t.Error(err)
		}
	}()
	journal.KeepHistory(time.Nanosecond)
	state := core.NewState("fixture", core.DefaultLimits())
	if _, err := journal.Replay(state); err != nil {
		t.Fatal(err)
	}
	anchor, present := journal.Anchor()
	if !present || !slices.Contains(state.RequiredFeatures, core.FeatureSeatHold) ||
		!slices.Contains(anchor.Features, core.FeatureSeatHold) {
		t.Fatal("the writer and snapshot must both fence readers that would reopen the closed route")
	}
}

func TestSeatStatusRejectsAmbiguousName(t *testing.T) {
	const version = "2026-07-28"
	srv, _, _ := restartableQueueServer(t, t.TempDir())
	observer := toolCall(t, srv, "register", map[string]any{"name": "observer"})["token"]
	const label = "Seat Fixture"
	var ids []string
	for _, nonce := range []string{"seat-fixture-left", "seat-fixture-right"} {
		reg := toolCall(t, srv, "register", map[string]any{"name": label, "nonce": nonce})
		id, ok := reg["agent_id"].(string)
		if !ok || slices.Contains(ids, id) {
			t.Fatal("setup did not create two seats sharing a name")
		}
		ids = append(ids, id)
	}
	if got := seatView(t, srv, version, observer, label); got["code"] != "E_AMBIGUOUS_AGENT" {
		t.Fatalf("ambiguous name was not refused: %v", got)
	}
	for _, id := range ids {
		assertSeatHold(t, seatView(t, srv, version, observer, id), id, "register", 1)
	}
}

func TestSeatStatusTracksMergeSurvivor(t *testing.T) {
	for _, route := range []string{"direct", "approved-merge", "approved-recovery"} {
		t.Run(route, func(t *testing.T) {
			const version = "2026-07-28"
			f := newSupportedMerge(t, version)
			switch route {
			case "direct":
				args := f.args()
				plan := f.call("merge_agents", args)
				args["dry_run"], args["fence"] = false, plan["fence"]
				f.call("merge_agents", args)
			case "approved-merge":
				_, token, err := f.e.HumanAgent(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				f.call("check_in", map[string]any{"token": token})
				plan := f.call("merge_agents", f.args())
				request := f.call("send", map[string]any{
					"token": f.lead["token"], "to": "human", "type": "request", "body": "merge fixture",
					"merge": map[string]any{"from": f.source["agent_id"], "into": f.into["agent_id"], "fence": plan["fence"]},
				})
				approved := f.call("respond", map[string]any{"token": token, "msg_serial": request["msg_serial"], "disposition": "approve"})
				if approved["merged"] == nil {
					t.Fatalf("fixture did not approve merge: %v", approved)
				}
			case "approved-recovery":
				f.call("update", map[string]any{"token": f.into["token"], "name": "worker-recovery"})
				serial := coordinatorRecoveryRequest(f)
				f.call("check_in", map[string]any{"token": f.into["token"]})
				approved := f.call("respond", map[string]any{"token": f.into["token"], "msg_serial": serial, "disposition": "approve"})
				if approved["recovered"] == nil {
					t.Fatalf("fixture did not approve recovery: %v", approved)
				}
			}
			id, observer := f.into["agent_id"], f.lead["token"]
			method := "merge"
			if route == "approved-recovery" {
				method = "recovery"
			}
			before := seatView(t, f.srv, version, observer, id)
			assertSeatHold(t, before, id, method, 2)
			f.stop()
			srv, _, _ := supportedMergeServer(t, f.dir)
			assertSeatReplay(t, before, seatView(t, srv, version, observer, id))
		})
	}
}

func TestSeatStatusTracksAdoptionOnce(t *testing.T) {
	for _, route := range []string{"direct-then-approval", "approval"} {
		t.Run(route, func(t *testing.T) {
			const version = "2026-07-28"
			dir := t.TempDir()
			f := newAdoptionFixture(t, version, dir)
			f.call("send", map[string]any{"token": f.sender, "to": "lost", "type": "request", "body": "unread work"})
			request := f.call("send", map[string]any{"token": f.heir, "to": "lead", "type": "request", "adopt": "lost", "body": "recover my abandoned mailbox"})["msg_serial"]
			f.abandon()
			var direct map[string]any
			if route == "direct-then-approval" {
				done := f.call("adopt_agent", map[string]any{"token": f.lead, "agent": "lost", "into": "heir"})
				if done["messages"] != float64(1) {
					t.Fatalf("fixture did not adopt mail: %v", done)
				}
				direct = seatView(t, f.srv, version, f.sender, "heir")
				assertSeatHold(t, direct, "heir", "adoption", 2)
			}
			approved := f.call("respond", map[string]any{"token": f.lead, "msg_serial": request, "disposition": "approve"})
			if approved["state"] != "approved" {
				t.Fatalf("fixture did not approve adoption: %v", approved)
			}
			before := seatView(t, f.srv, version, f.sender, "heir")
			assertSeatHold(t, before, "heir", "adoption", 2)
			if direct != nil {
				assertSeatReplay(t, direct, before)
			}
			f.stop()
			srv, _, _ := restartableQueueServer(t, dir)
			assertSeatReplay(t, before, seatView(t, srv, version, f.sender, "heir"))
		})
	}
}

func TestSeatStatusTracksCredentialRotation(t *testing.T) {
	const version = "2026-07-28"
	dir := t.TempDir()
	srv, _, stop := restartableQueueServer(t, dir)
	observer := toolCall(t, srv, "register", map[string]any{"name": "seat-observer"})["token"]
	seat := toolCall(t, srv, "register", map[string]any{"name": "seat-worker", "session_id": "rotation-fixture-session"})
	if observer == nil || seat["agent_id"] == nil || seat["token"] == nil {
		t.Fatal("fixture registration failed")
	}
	rotation := rpc(t, srv, version, "dibs/credentials/rotate", map[string]any{
		"agent_id": seat["agent_id"], "token": seat["token"], "new_token": strings.Repeat("f", 64),
		"new_nonce": strings.Repeat("a", 64), "expected_generation": 0, "session_id": "rotation-fixture-session",
	})
	result, _ := rotation["result"].(map[string]any)
	if result["credential_generation"] != float64(1) {
		t.Fatalf("fixture rotation did not commit: %v", rotation["error"])
	}
	before := seatView(t, srv, version, observer, seat["agent_id"])
	assertSeatHold(t, before, seat["agent_id"], "credential_rotation", 2)
	if before["session_route"] != "closed" {
		t.Fatalf("rotation installed a caller-held nonce: %v", before)
	}
	stop()
	srv, _, _ = restartableQueueServer(t, dir)
	assertSeatReplay(t, before, seatView(t, srv, version, observer, seat["agent_id"]))
}

func TestSeatStatusDoesNotInventOldOpenings(t *testing.T) {
	const version = "2026-07-28"
	dir := t.TempDir()
	// Produced by the baseline 872e7411 writer and compactor. This published
	// fixture uses an all-zero test key and contains only synthetic seats.
	for _, name := range []string{"ledger.jsonl", ledger.SnapshotName} {
		data, err := os.ReadFile(filepath.Join("testdata", "pre-seat-hold", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "key"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	anchor, present, err := ledger.SnapshotAnchor(filepath.Join(dir, "ledger.jsonl"))
	if err != nil || !present || anchor.Serial != 1 || slices.Contains(anchor.Features, core.FeatureSeatHold) {
		t.Fatalf("invalid pre-feature fixture: %+v, %v", anchor, err)
	}
	srv, _, _ := restartableQueueServer(t, dir)
	observer := toolCall(t, srv, "register", map[string]any{"name": "seat-observer"})["token"]
	for _, id := range []string{"old-snapshot-seat", "old-tail-seat"} {
		got := seatView(t, srv, version, observer, id)
		assertSeatHold(t, got, id, "unknown", 0)
		if got["session_route"] != "open" {
			t.Fatalf("the legacy nonce-less seat can still reopen by session: %v", got)
		}
	}
	token := "old-tail-seat-credential"
	toolCall(t, srv, "check_in", map[string]any{"token": token})
	refused := toolCall(t, srv, "update", map[string]any{"token": token, "close_session_route": true})
	if refused["ok"] == true || refused["code"] == nil || refused["hint"] == nil {
		t.Fatalf("closing without a saved nonce needs a corrective refusal: %v", refused)
	}
}
