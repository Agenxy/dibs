// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// The ledger's on-disk field names are FROZEN. This test is what makes that
// true rather than merely intended.
//
// Every other test in this package writes and reads with the same code, so a
// renamed struct tag is invisible to all of them: the new name is written, the
// new name is read, everything passes, and every ledger written before the
// rename becomes unreplayable. The daemon would refuse to start on a board that
// was working yesterday, and `dibs verify` would say the chain is intact
// because the bytes are unchanged: the hash chain protects the LINES, not the
// meaning of the keys inside them.
//
// This is not hypothetical, and it is no longer even a warning: it happened
// here. The rename of the participant from `Lane` to `Agent` touched 196 Go
// identifiers, several carrying `json:"lane_kind"`. The compiler cannot help,
// because both spellings compile, and neither could this test, because the
// same text sweep that renamed the tags rewrote the frozen list below to match,
// along with the sentence you are reading, which said "from `Agent` to `Agent`"
// until someone read it. Every release up to v0.0.4 wrote `lane_kind`; the
// build after it read `agent_kind`; this test passed throughout, and every
// persistent agent on an upgraded board came back ephemeral.
//
// So the list is fingerprinted. A literal list defends against a careless
// rename; a fingerprint defends against a thorough one, because a sweep that
// rewrites the words will not rewrite the hash. Updating the wire format now
// takes two deliberate edits, and that is the entire point of it.
//
// An Op field's Go identifier may be renamed; the tag it carries may not. A
// field reachable from core.State is different: the snapshot is gob, keyed by
// Go name, and TestSnapshotGoFieldNamesAreFrozen guards those names.
// New transient ingress fields tagged json:"-" never reach disk and need no frozen entry.
func TestLedgerFieldNamesAreFrozen(t *testing.T) {
	led, path := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())

	// Representative of every op family that carries payload, so the frozen set
	// below covers the tags that actually reach disk.
	apply(t, st, led, &core.Op{
		Kind: core.OpRegister, Name: "alpha", NewToken: "ta",
		Nonce: "n-a", AgentKind: core.KindPersistent, PID: 42, SessionID: "s-1",
		Agent: &core.AgentInfo{Harness: "test", CWD: "/tmp", Host: "h"},
	}, t0)
	p := apply(t, st, led, &core.Op{
		Kind: core.OpProjectCreate, Token: "ta", Name: "Tools", ProjectManagers: []string{"alpha"},
		ProjectCharter: map[string]string{"outside_mail": "open"},
	}, t0)
	apply(t, st, led, &core.Op{
		Kind: core.OpProjectJoin, Token: "ta", ProjectID: p["project_id"].(string), ProjectVersion: 1,
	}, t0)
	apply(t, st, led, &core.Op{Kind: core.OpAckBoard, Token: "ta"}, t0.Add(time.Second))
	apply(t, st, led, &core.Op{
		Kind:           core.OpHostCredentialAdd,
		HostCredential: &core.HostCredential{HostID: "joined-fixture", Label: "Fixture", Verifier: strings.Repeat("b", 64)},
	}, t0.Add(time.Second))
	apply(t, st, led, &core.Op{
		Kind: core.OpSetSlot, Token: "ta", Text: "work",
		Dirs: []string{"/d"}, Refs: []string{"pr:1"},
	}, t0.Add(2*time.Second))
	apply(t, st, led, &core.Op{
		Kind: core.OpClaim, Token: "ta", Path: "/repo",
		Mode: core.ClaimExclusive, Note: "mine",
	}, t0.Add(3*time.Second))
	apply(t, st, led, &core.Op{Kind: core.OpRegister, Name: "beta", NewToken: "tb"}, t0.Add(4*time.Second))
	apply(t, st, led, &core.Op{Kind: core.OpAckBoard, Token: "tb"}, t0.Add(5*time.Second))
	mail := apply(t, st, led, &core.Op{
		Kind: core.OpSendMessage, Token: "ta", To: "beta",
		MsgType: core.MsgQuestion, Body: "?", OpID: "op-1", DeadlineSec: 60, MailTrafficV1: true,
	}, t0.Add(6*time.Second))["msg_serial"].(uint64)
	apply(t, st, led, &core.Op{
		Kind: core.OpContactEscalate, MsgSerial: mail,
		ContactBinding: &core.ContactBinding{
			HostID: "joined-fixture", Session: "fixture-session",
			Thread: "fixture-thread", Harness: "codex", Surface: "chatgpt-app",
		},
	}, t0.Add(6*time.Second))
	apply(t, st, led, &core.Op{
		Kind: core.OpSpaceOpen, Token: "ta", Space: "work",
		Text: "a topic", Exclusive: true,
		Predicted: []core.PredFile{{Path: "a.go", Weight: 1}},
	}, t0.Add(7*time.Second))
	apply(t, st, led, &core.Op{
		Kind: core.OpSpaceJoin, Token: "tb", Space: "work",
		Score: 0.8, Threshold: 0.3, ScorerID: "s", ScorerVersion: "1",
		Evidence: []string{"a.go"}, Auto: true,
	}, t0.Add(8*time.Second))
	expiryCutoff := t0.Add(8 * time.Second)
	apply(t, st, led, &core.Op{
		Kind: core.OpSweep, StaleAgents: []string{"beta"},
		AlivePIDs: []int{42}, ExpiryCutoff: &expiryCutoff,
	}, t0.Add(9*time.Second))
	const codexThread = "01a10520-0000-7000-8000-000000000025"
	apply(t, st, led, &core.Op{
		Kind: core.OpRegister, Name: "terminal-worker", SessionID: codexThread,
		Agent: &core.AgentInfo{HostID: "joined-fixture"},
	}, t0.Add(10*time.Second))
	apply(t, st, led, &core.Op{
		Kind: core.OpCodexTurnObserved, AgentID: "terminal-worker", CodexTurnReport: &core.CodexTurnReport{
			Session: codexThread, Thread: codexThread, HostID: "joined-fixture", CompletedAt: t0.Add(11 * time.Second),
			Outcome: core.CodexTurnError, Failures: 1,
		},
	}, t0.Add(11*time.Second))
	apply(t, st, led, &core.Op{
		Kind: core.OpClaudeColdObserved, ColdClaudeSince: t0, ContactOnce: true,
		ColdClaudeSeats: []core.ClaudeColdSeat{{
			Agent: "terminal-worker", CreatedSerial: st.Agents["terminal-worker"].CreatedSerial,
			Session: codexThread, AppSession: "local_wire-fixture",
		}},
	}, t0.Add(12*time.Second))
	_ = led.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// The envelope: what every ledger line carries.
	wantEnvelope := map[string]bool{
		"s": true, "t": true, "prev": true, "op": true, "n": true, "e": true,
	}
	// The op payload: the union of every tag that reached disk above.
	wantOp := map[string]bool{
		"contact_once": true,
		// Future puts record capacity/eviction; absent retains the legacy fold.
		"blob_admission":   true,
		"retention_inputs": true,
		"fold_inputs":      true,
		// Additive notify-only service authority. Never rename these tags.
		"service_sender": true, "service_id": true,
		"bridge_credential_custody": true, "expected_credential_generation": true,
		"board_link": true, "link_id": true, "link_transfer": true, "link_receipt": true, "public_members": true,
		// Additive project state and explicit charter consent.
		"project_id": true, "project_managers": true, "project_charter": true, "project_version": true,
		"project_assignment": true, "project_power": true,
		// Additive daemon observation of a replacement process on check-in.
		"process_refresh": true,
		// Additive admission decision; older registrations omit all three fields.
		"full_board_policy": true, "displaced": true, "capacity_human": true,
		// Additive bridge evidence; every historical tag remains unchanged.
		"bridge_surface_evidence": true,
		// Additive page selection on activity_checkpoint; historical check_in
		// keeps read-all semantics. Existing tag spellings remain frozen.
		"mailbox_serials": true,
		// Three additive decisions: new send capacity, bulk FYI prefix, contact reason.
		"mailbox_capacity": true, "mailbox_unread_only": true, "supersedes": true, "notify_through_serial": true, "contact_mailbox_full": true,
		// The contact_diagnosed op adds its evidence class. Old contacts omit it.
		"contact_reason": true, "antigravity_step": true, "quota_reset_at": true, "quota_failed_at": true,
		"contact_binding":   true,
		"codex_turn_report": true,
		"notify_announced":  true, "notify_consumption": true,
		// Atomic daemon stall notice and its request watermark, additive only.
		"declaration_serial": true, "stalled_worker": true, "stalled_worker_host": true,
		// App-restart observation and coordinator settings are new op kinds,
		// not reinterpretations of older fields. These names are frozen once
		// the first restart/setting is written to the ledger.
		"restart_epoch": true, "restart_baseline": true,
		"restart_observed_at": true, "restart_notices": true,
		"cold_claude_since": true, "cold_claude_seats": true,
		"setting_key": true, "setting_value": true,
		// Former-name release is one additive effect; no historical tag changes.
		"release_names": true,
		// New task-queue decisions; historical tags below stay byte-for-byte.
		"request_priority": true, "broadcast": true, "queue_debt": true, "queue_priority": true, "queue_reset_priority": true, "queue_before": true, "queue_tail": true, "permission_actor": true, "permission_actor_created": true,
		// A new response's recorded review-retention decision. Older operations
		// omit it and retain their historical GC semantics; never rename it.
		"retain_until": true,
		"kind":         true, "agent": true, "name": true, "pid": true, "token": true,
		"nonce": true, "agent_kind": true, "session_id": true, "agent_id": true,
		"host_credential": true, "incident_floor": true, "human_binding": true,
		// A nonce the DAEMON generated for a caller that sent none, used only
		// if the registration creates an agent. Added in v0.0.7 when persistent became the default
		// and every agent started getting a nonce whether it asked or not: it is
		// what still lets `session_id` reattach an agent that never chose a
		// credential of its own. Renaming it would read as false on replay, and
		// every such agent would silently lose context-loss recovery and fork a
		// sibling that cannot read its own mail.
		"minted_nonce": true,
		// The OTHER name one harness session goes by, joined by the daemon at
		// ingress. Frozen from the day it shipped, like every tag here: it
		// records which agent a lifecycle hook resolves to, so renaming it later
		// would silently unbind every agent on replay and wake nobody, reporting
		// success throughout.
		"session_alias": true,
		// The session a register ARRIVED from, kept whether or not the alias
		// above was granted. It is what tells a coordinator's puppet from a
		// third party when a mailbox is adopted (core.Agent.SameHands): a
		// rename would silently reopen that route on every replayed board.
		"registered_from": true,
		"slot_id":         true, "text": true, "dirs": true, "refs": true,
		"to": true, "msg_type": true, "body": true, "deadline_sec": true, "op_id": true,
		// merge_agents names two rows: `to` is the forked one being absorbed
		// and this is the seat that survives. A NEW tag rather than a reused
		// one, deliberately: reusing an existing tag for a second meaning is
		// the same silent data loss as renaming, with the rename already done.
		// Renaming THIS later would replay every merge as a merge into the
		// empty string, which applyMerge reads as an agent that no longer
		// exists and skips, so the fold would quietly undo repairs.
		"merge_into":  true,
		"merge_actor": true, "merge": true,
		// Recovery is additive; all historical keys stay unchanged.
		"recovery": true, "recovery_actor": true, "recovery_declaration_times": true, "shared_recovery_window": true,
		"path": true, "mode": true, "note": true,
		"space": true, "exclusive": true, "predicted": true,
		// The coordinate systems a declaration was scored in (#39): the
		// fingerprint of the history behind `predicted`, and the same
		// declaration scored in every peer clone's index. Two clones with
		// divergent histories are compared inside a system they share, and a
		// rename here would silently drop that on replay: every cross-clone
		// comparison would fall back to two disjoint sets and a zero.
		"index": true, "footprints": true,
		// Whether that index was shipped by an agent: the provenance that
		// keeps a shipped index from deciding a membership after the cache
		// has forgotten its fingerprint. A rename would silently let every
		// recorded footprint decide one on replay.
		"index_supplied": true,
		// The two ids a host_renamed op carries. Renaming either would make
		// the op a no-op on replay, and the machine would go back to being
		// two machines to its own board: rows renamed on the day, not on
		// the next replay.
		"host_was": true, "host_now": true,
		"score": true, "threshold": true, "scorer_id": true, "scorer_version": true,
		"evidence": true, "auto": true,
		"stale_agents": true, "alive_pids": true,
		"no_process": true, "adopt_authorised": true, "choices": true, "grant": true, "adopt": true,
		// Additive replay-gated adoption repair and exact earlier receipt.
		"adoption_recovery": true, "prior_adoption_serial": true, "mail_traffic_v1": true,
		"merge_adoptions": true,
		// The version-bearing new-kind marker records its durable reader set.
		"required_features": true,
		// Declared by core.Op and reachable on disk, though the fixture below
		// does not exercise every one. They were entirely unfrozen until the
		// type check underneath this list was added: seventeen tags, more than
		// a third of the format, protected by nothing. A rename of any of them
		// would have replayed as success with the field silently zero, which is
		// the exact failure `lane_kind` -> `agent_kind` caused across every
		// release to v0.0.4.
		"description": true, "proc_start": true, "resume_id": true,
		"parent": true, "parent_nonce": true, "claim_verified": true,
		"reattach_parent_created": true,
		"activity":                true, "holds": true, "disposition": true,
		"msg_serial": true, "msg_serials": true, "attachments": true,
		"blob": true, "mime": true, "size": true,
		"dead_agents": true, "give_up_announce": true,
		// purge_mail: whether THIS sweep may take a purged agent's mailbox with
		// it. Absent on every sweep written before v0.0.7, and that absence is
		// load-bearing: it is what makes those ops replay with the semantics
		// they were written under instead of today's.
		"purge_mail":    true,
		"expiry_cutoff": true,
		// restore_nonce: whether THIS register may put a recovered agent's
		// nonce back. Same shape as purge_mail and load-bearing in the same
		// way. Absent on every register written before v0.0.7, and that
		// absence is what stops a v0.0.6 ledger replaying into a board with an
		// extra sibling agent in it.
		"restore_nonce": true,
		// session_guessed: whether THIS op's session alias was inferred by the
		// daemon from the working directory rather than stated by the caller. A
		// guess yields to a first-hand claim; without the distinction recorded,
		// a mis-bound session id is permanent. Historical ops lack the field,
		// decode false, and are therefore treated as STATED, which is the
		// conservative reading: nothing already on disk starts yielding.
		"session_guessed": true,
		// session_taken_from: the agent that held this register's session id and
		// is losing it. A session id names one harness thread, and the register
		// path refused any id another agent held unless that agent was closed,
		// so a DORMANT row blocked the live session behind it forever. Resolved
		// at ingress and recorded here so replay strips the same row rather than
		// re-deciding what "dormant" means today.
		"session_taken_from": true,
		// session_alias_taken_from: the row a register's ALIAS was taken from,
		// beside the primary's, so a take of two bindings replays as it ran.
		// Round forty-nine of the v0.0.7 review.
		"session_alias_taken_from": true,
		// release_session: whether THIS update gives up the caller's own session
		// bindings. The repair for a binding that is already wrong, and only ever
		// the caller's own, so it can strand nothing but itself.
		"release_session":     true,
		"close_session_route": true, // one-way session route closure
		"record_seat_hold":    true, // additive observation changes no historic fold
		"bind_if_unbound":     true,
		// v7_semantics: which version's fold semantics this op was written
		// under. Two v0.0.7 repairs changed what an existing op does, so
		// replaying an older ledger through them would reconstruct a different
		// board; ops that lack this decode false and keep what they had.
		"v7_semantics": true,
		// keep_archived_nonce: whether THIS sweep leaves an archived agent its
		// nonce instead of clearing it with the token. Same shape as purge_mail
		// and v7_semantics: it changes what an ALREADY LEDGERED op kind does, so
		// a sweep recorded before it existed decodes false and archives exactly
		// as it did. A separate flag rather than a fifth rider on v7_semantics,
		// because that one is already true on every op written since v0.0.7 and
		// reusing it would apply a v0.0.8 decision to months of recorded history.
		"keep_archived_nonce": true,
		// take_identity: whether THIS register may apply the identity it
		// carries to a row that is still live, and count a differing one as a
		// change. The live resume path decided "changed" from sessions and pid
		// alone and dropped the identity on every ledgered change that was not
		// a session move; those ops are on disk, and applying the identity to
		// them on replay would rebuild a cwd, a checkout root and every claim's
		// portable name that the daemon never held. Absent decodes false.
		"take_identity": true,
		// waiting and recheck_sec: a declaration that is BLOCKED rather than in
		// progress, and when to look again. They decide whether a turn ending
		// with the declaration open is continued, so a rename would silently
		// turn every recorded wait back into work in progress.
		"waiting":     true,
		"recheck_sec": true,
		// keep_owed: whether THIS sweep keeps an approved request its
		// recipient still owes. Same shape as keep_archived_nonce: absent
		// decodes false and the sweep deletes what it always deleted.
		"keep_owed": true,
		// blob_max_age: the attachment age bound THIS sweep clears at. Same
		// shape again: absent decodes zero and the sweep clears nothing by
		// age, which is what every sweep before the bound did.
		"blob_max_age": true,
		// A request as a task (core/progress.go): the steps its sender names,
		// the step a progress report ticks, and where done says the work
		// landed. A rename would replay every task with no steps, no ticks
		// and no deliverable, reporting success.
		"milestones": true, "milestone": true, "deliverable": true,
		// track: keep this request as an MCP task for TaskTTL. A rename would
		// replay every tracked request as untracked and sweep it in fifteen
		// minutes, under a task its sender is still polling.
		"track": true,
		// New withdrawal op's replacement reference; all old tags stay frozen.
		"superseded_by": true,
		// Additive delivery prefix and recorded review upgrade epoch; no retags.
		"outcome_through_serial": true, "review_read_cutoff_serial": true,
		// Additive contact read on an existing activity_checkpoint carrier.
		"contact_notice_through_serial": true,
		// New delivery-start timing and daemon-authored contact receipts.
		// Absent fields keep historical send-time expiry and no contact state.
		"delivery_start": true, "contact_serial": true,
	}

	// Every tag the Op DECLARES, not merely the ones this fixture happens to
	// write. The check below compares what reached disk, which protects a field
	// once it is in use and is blind to one that is not yet: `no_process` and
	// `adopt_authorised` were both added and neither tripped anything, because
	// no op in the fixture set them. They are on disk the moment a human
	// registers or a mailbox is adopted, so "not exercised here" is not the
	// same as "not part of the format".
	//
	// A new wire field must be declared. That is the whole cost of the rule,
	// and it is what stops the next one being invisible.
	for _, tag := range declaredOpTags() {
		if !wantOp[tag] {
			t.Errorf("core.Op declares json tag %q, which is not in this test's frozen "+
				"list. Every field that can reach disk is part of the on-disk format, "+
				"whether or not this fixture writes it: add it here deliberately, and "+
				"remember that RENAMING one later is silent data loss rather than a "+
				"rename", tag)
		}
	}

	// AND THE OTHER WAY. Declared tags must be frozen, and frozen tags must
	// still be declared: a field retired to json:"-" leaves the frozen list
	// and its fingerprint untouched, the fixture never wrote it, and the op
	// applies with that field zero while replay reports success, which is
	// the exact loss this guard exists to stop. The seven-field check below
	// is the fixture's own coverage; this is the whole list. Found by the
	// pre-release review, round twelve.
	declaredOp := map[string]bool{}
	for _, tag := range declaredOpTags() {
		declaredOp[tag] = true
	}
	for tag := range wantOp {
		if !declaredOp[tag] {
			t.Errorf("frozen op tag %q is no longer declared on core.Op: a retired field "+
				"stops nothing, every ledger holding it replays with that decision zero, "+
				"and the fold reports success", tag)
		}
	}
	// AND THE IDENTITY THE OP CARRIES. core.AgentInfo is serialised inside
	// `op.agent`, so its tags are on disk exactly as the Op's own are, and none
	// of them were frozen until this list existed. The repo trio is the one that
	// matters most: the fold decides whether two agents are in one project from
	// those three strings, and a rename would leave every historical op saying
	// "no evidence" while replay reported success.
	wantAgent := map[string]bool{
		"harness": true, "version": true, "surface": true, "model": true,
		"provider": true, "effort": true, "claude_relay": true,
		"hosted_by": true, "hosted_by_created": true,
		"title": true, "cwd": true, "project": true, "branch": true, "host": true,
		// The repository identity, RECORDED because the fold cannot call Git.
		// repo_dir and repo_remote decide whether two checkouts are one project;
		// repo_roots settles the case neither can, a clone whose origin was
		// removed. repo_root is the checkout's own top level, which is what a
		// claim's portable name is measured from.
		"repo_dir": true, "repo_remote": true, "repo_roots": true, "repo_root": true,
		// host_id: WHICH COMPUTER, as a key rather than as the `host` label
		// beside it. The fold suppresses an absolute-path claim collision between
		// two agents whose host ids differ, so a rename would silently make every
		// historical agent's machine unknown, and unknown means "collide as
		// before": the safe direction, and still a decision nobody made.
		"host_id": true,
	}
	declaredAgent := map[string]bool{}
	for _, tag := range declaredAgentTags() {
		declaredAgent[tag] = true
		if !wantAgent[tag] {
			t.Errorf("core.AgentInfo declares json tag %q, which is not in this test's "+
				"frozen list. It travels to disk inside op.agent, so it is part of the "+
				"on-disk format: add it here deliberately", tag)
		}
	}
	for tag := range wantAgent {
		if !declaredAgent[tag] {
			t.Errorf("frozen agent tag %q is no longer declared on core.AgentInfo: every "+
				"ledger holding it replays with that field zero, and the fold reports "+
				"success", tag)
		}
	}
	// AND ITS FINGERPRINT, for the reason the Op's and the Message's have
	// one: a repository-wide rename of `repo_remote` rewrites the tag and
	// the entry above together and the two lists stay in step with each
	// other while every historical op decodes the field as empty. Round
	// seven of the pre-release review found this list alone unfingerprinted.
	if got := fingerprint(wantAgent); got != frozenAgentFingerprint {
		t.Errorf("the frozen agent-identity list changed.\n"+
			"  got  %s\n  want %s\n\n"+
			"  If you renamed a tag: every ledger written before the change replays\n"+
			"  with that field silently zero, and for the repo trio that means the fold\n"+
			"  can no longer tell one project from another. Put the old tag back.\n"+
			"  If you genuinely added a field, this is deliberate: set\n"+
			"    frozenAgentFingerprint = %q", got, frozenAgentFingerprint, got)
	}

	seenEnvelope := map[string]bool{}
	seenOp := map[string]bool{}
	seenCodexHost := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("ledger line is not JSON: %v", err)
		}
		for k := range rec {
			seenEnvelope[k] = true
			if !wantEnvelope[k] {
				t.Errorf("UNEXPECTED ledger envelope field %q: the on-disk format changed. "+
					"If this is deliberate, existing ledgers stop replaying; if it is a rename, "+
					"put the old tag back.", k)
			}
		}
		// The op is encrypted at rest, so decrypt through the box the way Replay
		// does rather than reading the ciphertext.
		var l Line
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("ledger line does not fit Line: %v", err)
		}
		if err := led.box.DecryptOp(l.Op); err != nil {
			t.Fatalf("decrypt: %v", err)
		}
		blob, err := json.Marshal(l.Op)
		if err != nil {
			t.Fatal(err)
		}
		var op map[string]json.RawMessage
		if err := json.Unmarshal(blob, &op); err != nil {
			t.Fatal(err)
		}
		if report, ok := op["codex_turn_report"]; ok {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(report, &fields); err != nil {
				t.Fatal(err)
			}
			seenCodexHost = string(fields["host_id"]) == `"joined-fixture"`
		}
		for k := range op {
			seenOp[k] = true
			if !wantOp[k] {
				t.Errorf("UNEXPECTED op field %q in a %s op: a struct tag changed. "+
					"Renaming the Go identifier is fine; renaming the tag breaks every "+
					"ledger written before the change.", k, opKind(op))
			}
		}
	}
	if !seenCodexHost {
		t.Error("op.codex_turn_report.host_id did not survive the ledger round trip")
	}

	// The other direction: a tag that VANISHES is just as bad, and a test that
	// only checks for unexpected keys would not notice.
	for _, k := range []string{
		"kind", "agent", "name", "token", "space", "score", "predicted", "host_credential",
		"expiry_cutoff", "contact_binding",
	} {
		if !seenOp[k] {
			t.Errorf("op field %q is no longer written: an existing ledger's %q "+
				"would be silently ignored on replay", k, k)
		}
	}
	for _, k := range []string{"s", "t", "prev", "op"} {
		if !seenEnvelope[k] {
			t.Errorf("ledger envelope field %q is no longer written", k)
		}
	}

	if t.Failed() {
		var got []string
		for k := range seenOp {
			got = append(got, k)
		}
		sort.Strings(got)
		t.Logf("op fields actually written: %s", strings.Join(got, " "))
	}

	// The fingerprint. See the doc comment: this is what a text sweep cannot
	// keep in step with, and it is the only reason a rename has to be noticed.
	legacyOp := map[string]bool{}
	preBlobOp := map[string]bool{}
	preCredentialOp := map[string]bool{}
	preBothOp := map[string]bool{}
	preRetentionOp := map[string]bool{}
	preFoldOp := map[string]bool{}
	preHumanBindingOp := map[string]bool{}
	preSeatHoldOp := map[string]bool{}
	preSharedRecoveryOp := map[string]bool{}
	preExpiryCutoffOp := map[string]bool{}
	preContactBindingOp := map[string]bool{}
	preContactOnceOp := map[string]bool{}
	for key := range wantOp {
		if key == "contact_once" {
			continue
		}
		preContactOnceOp[key] = true
		if key == "contact_binding" {
			continue
		}
		preContactBindingOp[key] = true
		if key == "expiry_cutoff" {
			continue
		}
		preExpiryCutoffOp[key] = true
		if key == "shared_recovery_window" {
			continue
		}
		preSharedRecoveryOp[key] = true
		if key == "record_seat_hold" || key == "close_session_route" {
			continue
		}
		preSeatHoldOp[key] = true
		if key == "human_binding" {
			continue
		}
		preHumanBindingOp[key] = true
		if key == "incident_floor" {
			continue // added after the older fingerprints below
		}
		if key == "fold_inputs" {
			continue // additive non-drop carrier; keep the exact #908 vocabulary
		}
		preFoldOp[key] = true
		if key == "retention_inputs" {
			continue // additive carrier; preserve every earlier vocabulary below
		}
		preRetentionOp[key] = true
		if key != "blob_admission" {
			preBlobOp[key] = true
		}
		credential := key == "bridge_credential_custody" || key == "expected_credential_generation"
		if !credential {
			preCredentialOp[key] = true
			if key != "blob_admission" {
				preBothOp[key] = true
			}
		}
		switch key {
		case "service_sender", "service_id", "blob_admission", "bridge_credential_custody", "expected_credential_generation":
		default:
			legacyOp[key] = true
		}
	}
	if got := fingerprint(preContactBindingOp); got != "sha256:34e26b719182fb05" {
		t.Fatalf("existing op tags changed with contact binding: %s", got)
	}
	if got := fingerprint(preExpiryCutoffOp); got != "sha256:391268b92c0f2b4f" {
		t.Fatalf("existing op tags changed with the sweep expiry cutoff: %s", got)
	}
	if got := fingerprint(preSharedRecoveryOp); got != "sha256:4fc1747de1b9c860" {
		t.Fatalf("existing op tags changed with shared process recovery: %s", got)
	}
	if got := fingerprint(preSeatHoldOp); got != "sha256:3f2b1bc3407ae1c3" {
		t.Fatalf("existing op tags changed with seat hold: %s", got)
	}
	if got := fingerprint(preHumanBindingOp); got != frozenPreHumanBindingOpFingerprint {
		t.Fatalf("pre-operator-binding op tags changed: %s", got)
	}
	if got := fingerprint(preFoldOp); got != "sha256:7b3b3f59c9d7f0a3" {
		t.Fatalf("pre-fold-input op tags changed: %s", got)
	}
	if got := fingerprint(preRetentionOp); got != "sha256:e44d0a3545a0818c" {
		t.Fatalf("pre-retention op tags changed: %s", got)
	}
	// Preserve BOTH merge parents and their common pre-feature vocabulary.
	if got := fingerprint(preBlobOp); got != "sha256:e1b72e2ff83a18d2" {
		t.Fatalf("pre-blob-decision op tags changed: %s", got)
	}
	if got := fingerprint(preCredentialOp); got != "sha256:8e500193b66820c5" {
		t.Fatalf("pre-credential-rotation op tags changed: %s", got)
	}
	if got := fingerprint(preBothOp); got != "sha256:168919119649d51e" {
		t.Fatalf("pre-blob-and-credential op tags changed: %s", got)
	}
	if got := fingerprint(legacyOp); got != "sha256:845743f6f7577be1" {
		t.Fatalf("non-service op tags changed: %s", got)
	}
	if got := fingerprint(preContactOnceOp); got != "sha256:e18bdebb1bb730c0" {
		t.Fatalf("existing op tags changed with once-only contacts: %s", got)
	}
	if got := fingerprint(wantOp); got != frozenOpFingerprint {
		t.Errorf("the frozen op-field list changed.\n"+
			"  got  %s\n  want %s\n\n"+
			"  If you renamed a tag: every ledger written before the change replays\n"+
			"  with that field silently zero. Put the old tag back.\n"+
			"  If you genuinely added a field, this is deliberate: set\n"+
			"    frozenOpFingerprint = %q", got, frozenOpFingerprint, got)
	}
	if got := fingerprint(wantEnvelope); got != frozenEnvelopeFingerprint {
		t.Errorf("the frozen envelope-field list changed: got %s, want %s",
			got, frozenEnvelopeFingerprint)
	}
}

// Fingerprints of the frozen sets above. Deliberately not derived from anything
// at build time: a value a sweep can recompute defends nothing.
const (
	// Updated deliberately when `session_alias` was added, again for
	// `purge_mail`, again for `restore_nonce`, again for `session_guessed`
	// `release_session` and `v7_semantics`, again for `session_taken_from`,
	// again for `session_alias_taken_from`, again for `registered_from`, and
	// again for `index_supplied`, again for `merge_into`, again for `waiting`
	// and `recheck_sec`, again for `keep_owed`, and again for `retain_until`: one new tag each
	// time, no rename. If you are here because a sweep moved
	// this value, the sweep is the bug, and the tag it renamed is the data
	// loss.
	// Task queue: eight additive op tags, no renamed/removed historical tags.
	// Withdrawal: one additive replacement reference; all old tags unchanged.
	// Inline reads add two tags; all historical tags stay frozen.
	// Alias release adds one tag; every historical spelling stays frozen.
	// App restart adds four observation tags and two setting tags; none renamed.
	// Stall notices add one declaration-version tag; every old spelling remains.
	// Contact notice reads add one checkpoint-prefix tag; no old tag changed.
	// Compact mailbox checkpoints add the selected serial list, without renaming.
	// FYI receipts add announcement ids and a consumption reason on old carriers.
	// Merge adds actor and typed effect tags; no historical tag renamed.
	// Daily traffic adds mail_traffic_v1; no historical spelling changed.
	// Bridge evidence adds one flag; every historical spelling remains frozen.
	// Recovery adds three op tags and one Message tag; no historical key changed.
	// required_features is additive; all earlier tags remain frozen.
	// Adds quota_reset_at; all prior tags stay frozen.
	// Adds codex_turn_report; all prior tags stay frozen.
	// Adds quota_failed_at. Removing it restores 386c7813cc9799ed.
	// Adds reattach_parent_created. Removing it restores c368bb2cb888ae3e.
	// Adds host_credential. Removing it restores e8494ad266521b15.
	// Adds only service_sender and service_id; removing those restores
	// 845743f6f7577be1, asserted independently above.
	// Mailbox credential ownership and the expected generation add two tags.
	// Blob inputs add only blob_admission. Both parents' fingerprints and the
	// common vocabulary are asserted independently above; no tag was renamed.
	// Retention adds one carrier; its predecessor is asserted separately above.
	// Fold inputs add one more; the complete #908 vocabulary stays independent.
	frozenOpFingerprint                = "sha256:e93aff19f912837b"
	frozenPreHumanBindingOpFingerprint = "sha256:9485ed0a6816ec3c"
	frozenEnvelopeFingerprint          = "sha256:fa4924db73ff6cd9"
	// The Message list had no fingerprint, and the list it guards sits in the
	// same file as the tags it is guarding. A sweep that renames `json:"grant"`
	// renames the adjacent `"grant": true` with it and this test goes on
	// passing: the exact co-edited-guard failure AGENTS.md describes, in the
	// guard written to stop it. Found by a pre-release review.
	// Updated for the newly added retain_until decision, with no renamed tags.
	// Task queue: nine additive message tags, no renamed/removed historical tags.
	// Withdrawal: three additive receipt fields; all old tags unchanged.
	// Worker review reads add one scalar; sender watermark is unchanged.
	// Stall notices add one durable declaration-version scalar, absent historically.
	// FYI receipts add an announcement serial and consumption reason only.
	// Merge adds typed effect and sender-ownership tags; no historical tag renamed.
	// Finished wake notices add finished_wake_notice_serial only.
	// Relay notices add claude_relay_session.
	frozenMessageFingerprint = "sha256:1cf2115b899ced5e"
	// The identity inside op.agent. Set when the fingerprint was added; one
	// new tag at a time from here, never a rename.
	frozenAgentFingerprint = "sha256:5f26d0a5603763db" // additive claude_relay
)

func fingerprint(set map[string]bool) string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sum := sha256.Sum256([]byte(strings.Join(keys, ",")))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

// Additive state from the unreleased upgrade op; no historical op/tag changed.
func TestUpgradeAwarenessSnapshotFieldsAreFrozen(t *testing.T) {
	raw, err := json.Marshal(core.State{LegacyAckAtCutoff: map[string]core.LegacyAckSnapshot{
		"agent": {CreatedSerial: 7, AckedSerial: 11},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	var agents map[string]json.RawMessage
	if err := json.Unmarshal(state["legacy_ack_at_cutoff"], &agents); err != nil {
		t.Fatal("frozen snapshot field missing:", err)
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(agents["agent"], &snapshot); err != nil {
		t.Fatal(err)
	}
	if string(snapshot["created_serial"]) != "7" || string(snapshot["acked_serial"]) != "11" || len(snapshot) != 2 {
		t.Fatal("frozen incarnation/awareness fields changed")
	}
	fields := map[string]bool{"legacy_ack_at_cutoff": true}
	for field := range snapshot {
		fields[field] = true
	}
	if fingerprint(fields) != "sha256:5bdef97d48678053" {
		t.Fatal("frozen upgrade-snapshot field list changed")
	}
}

func TestLinkTransferAndReceiptFieldsAreFrozen(t *testing.T) {
	for record, want := range map[reflect.Type][]string{
		reflect.TypeFor[core.LinkTransfer](): {
			"body", "deadline_s", "from", "origin", "outcome", "reply_to", "sequence", "to", "type",
		},
		reflect.TypeFor[core.LinkReceipt](): {"digest", "refusal", "sequence", "serial"},
		reflect.TypeFor[core.LinkedMail](): {
			"generation", "origin", "outbound", "receipt_serial", "refusal", "sequence", "state",
		},
	} {
		got := declaredTagsOf(record)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s ledger field names changed: got %v, want %v", record, got, want)
		}
	}
}

func TestHiveLinkWireFieldsAreFrozen(t *testing.T) {
	for _, test := range []struct {
		value any
		tags  []string
	}{
		{core.HiveBoardLink{}, []string{"offer", "evidence", "accepted_by", "policy_digest", "receipt_serial", "revoked"}},
		{core.HiveLinkOffer{}, []string{"source_node", "target_node", "source_pin", "target_pin", "nonce", "expires_at"}},
		{core.HiveLinkEvidence{}, []string{"hive_id", "local_generation", "local_sequence", "peer_generation", "peer_sequence", "observed_at", "records_expire_at"}},
	} {
		typ := reflect.TypeOf(test.value)
		var tags []string
		for i := range typ.NumField() {
			tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			tags = append(tags, tag)
		}
		if !slices.Equal(tags, test.tags) {
			t.Fatalf("%s ledger field names changed: %v", typ.Name(), tags)
		}
	}
}

func TestBoardLinkWireFieldsAreFrozen(t *testing.T) {
	want := map[string]bool{
		"id": true, "alias": true, "remote": true, "peer_pin": true, "invite_verifier": true,
		"invite_until": true, "issuer": true, "ready": true, "hive": true,
	}
	got := declaredTagsOf(reflect.TypeFor[core.BoardLink]())
	if len(got) != len(want) {
		t.Fatalf("board link ledger field names changed: %v", got)
	}
	for _, field := range got {
		if !want[field] {
			t.Fatalf("unexpected board link ledger field %q", field)
		}
	}
}

func TestHostCredentialWireFieldsAreFrozen(t *testing.T) {
	fields := map[string]bool{}
	for _, field := range declaredTagsOf(reflect.TypeFor[core.HostCredential]()) {
		fields[field] = true
	}
	if got := fingerprint(fields); got != "sha256:438eb981f2c4b10e" {
		t.Fatalf("host credential ledger field names changed: %s (%v)", got, fields)
	}
}

func TestServiceSenderWireFieldsAreFrozen(t *testing.T) {
	want := map[string]bool{
		"id": true, "name": true, "recipients": true, "recipient_created": true,
		"may_alert_human": true,
		"verifier":        true, "generation": true, "last_send_at": true, "last_send_serial": true,
	}
	got := declaredTagsOf(reflect.TypeFor[core.ServiceSender]())
	if len(got) != len(want) {
		t.Fatalf("service sender ledger fields changed: %v", got)
	}
	for _, tag := range got {
		if !want[tag] {
			t.Fatalf("service sender ledger field renamed: %s", tag)
		}
	}
}

// restart_notices is a nested payload on app_restart_observed. Freezing the
// outer Op tag alone would not catch a rename of the incarnation or slot
// fields within it: replay would report success and deliver the wrong notice.
func TestAppRestartNoticeFieldsAreFrozen(t *testing.T) {
	want := map[string]bool{
		"agent_id": true, "created_serial": true, "slots": true,
		"epoch": true, "observed_at": true,
	}
	got := declaredTagsOf(reflect.TypeOf(core.RestartNotice{}))
	if len(got) != len(want) {
		t.Fatalf("restart notice fields changed: %v", got)
	}
	for _, field := range got {
		if !want[field] {
			t.Errorf("unfrozen restart notice field %q", field)
		}
	}
	const frozenRestartNoticeFingerprint = "sha256:c98002d4e7cbbeff"
	if hash := fingerprint(want); hash != frozenRestartNoticeFingerprint {
		t.Errorf("restart notice field fingerprint changed: got %s, want %s", hash,
			frozenRestartNoticeFingerprint)
	}
}

func TestClaudeColdSeatFieldsAreFrozen(t *testing.T) {
	want := []string{"agent", "app_session", "created_serial", "host_id", "session"}
	got := declaredTagsOf(reflect.TypeFor[core.ClaudeColdSeat]())
	sort.Strings(got)
	if !slices.Equal(got, want) {
		t.Fatalf("cold Claude Desktop binding fields changed: got %v, want %v", got, want)
	}
}

// The slot reference is the compact, replayable link to declaration text.
// A tag rename would silently erase the version fence during ledger replay.
func TestAppRestartSlotReferenceFieldsAreFrozen(t *testing.T) {
	want := map[string]bool{"id": true, "updated_serial": true}
	got := declaredTagsOf(reflect.TypeOf(core.RestartSlotRef{}))
	if len(got) != len(want) {
		t.Fatalf("restart slot reference fields changed: %v", got)
	}
	for _, field := range got {
		if !want[field] {
			t.Errorf("unfrozen restart slot reference field %q", field)
		}
	}
	const frozenRestartSlotReferenceFingerprint = "sha256:aa9f0391db1ce33a"
	if hash := fingerprint(want); hash != frozenRestartSlotReferenceFingerprint {
		t.Errorf("restart slot reference field fingerprint changed: got %s, want %s", hash,
			frozenRestartSlotReferenceFingerprint)
	}
}

func opKind(op map[string]json.RawMessage) string {
	var k string
	_ = json.Unmarshal(op["kind"], &k)
	return k
}

// The op KIND strings are the other half of the on-disk contract: they are
// matched by value in Apply's switch, so a renamed constant makes every
// historical op of that kind fall through to "unknown" and stop replaying.
// Re-frozen at "wake" and "prune" on 2026-08-12, deliberately.
//
// A board written before this cannot be replayed by a version after it, and
// that is the second such break in this file's history. It was taken because
// "lane" is not a concept in Dibs any more and carrying the word in the
// persisted format to avoid one migration would mean carrying it forever.
//
// The blast radius was measured rather than assumed: these are the only two op
// kinds whose value still contained the old noun, and a real board of 96 ops
// contained neither. A ledger is affected only if it ever recorded a
// stalled-subagent wake or an admin prune.
func TestOpKindStringsAreFrozen(t *testing.T) {
	// ONE table, because two of them drifted.
	//
	// This was a map of constants iterated against a SEPARATE map of expected
	// strings, and the outer one omitted OpAdoptAgent and OpSpaceRetitle. Their
	// expected values sat in the inner map, unreachable, because the loop never
	// supplied those names: the comment said the new kinds were pinned and
	// renaming either left the test green. A pre-release review found it.
	//
	// That is the co-edited-guard shape again, in the arrangement that makes it
	// hardest to see: nothing was wrong with either map, only with the fact that
	// membership of one decided whether the other was consulted at all. Paired
	// here so a kind added to the table brings its expected string with it or
	// does not compile.
	for name, pair := range map[string]struct{ got, want string }{
		"OpServiceAdd":                {core.OpServiceAdd, "service_add"},
		"OpServiceRevoke":             {core.OpServiceRevoke, "service_revoke"},
		"OpServiceNotify":             {core.OpServiceNotify, "service_notify"},
		"OpRequireV17Features":        {core.OpRequireV17Features, "require_dibs_v0.0.17"},
		"OpRequireV19Features":        {core.OpRequireV19Features, "require_dibs_v0.0.19"},
		"OpRequireV24Features":        {core.OpRequireV24Features, "require_dibs_v0.0.24"},
		"OpRequireV20Features":        {core.OpRequireV20Features, "require_dibs_v0.0.20"},
		"OpRegister":                  {core.OpRegister, "register"},
		"OpProjectCreate":             {core.OpProjectCreate, "project_create"},
		"OpProjectJoin":               {core.OpProjectJoin, "project_join"},
		"OpProjectLeave":              {core.OpProjectLeave, "project_leave"},
		"OpProjectPublish":            {core.OpProjectPublish, "project_publish"},
		"OpProjectDecline":            {core.OpProjectDecline, "project_decline"},
		"OpProjectLeaveRequest":       {core.OpProjectLeaveRequest, "project_leave_request"},
		"OpProjectNotified":           {core.OpProjectNotified, "project_notified"},
		"OpLinkEnqueue":               {core.OpLinkEnqueue, "link_enqueue"},
		"OpLinkReceive":               {core.OpLinkReceive, "link_receive"},
		"OpLinkRefuse":                {core.OpLinkRefuse, "link_refuse"},
		"OpLinkReceipt":               {core.OpLinkReceipt, "link_receipt"},
		"OpLinkInvite":                {core.OpLinkInvite, "link_invite"},
		"OpHiveLinkOffer":             {core.OpHiveLinkOffer, "hive_link_offer"},
		"OpHiveLinkAccept":            {core.OpHiveLinkAccept, "hive_link_accept"},
		"OpHiveLinkConfirm":           {core.OpHiveLinkConfirm, "hive_link_confirm"},
		"OpLinkPrepare":               {core.OpLinkPrepare, "link_prepare"},
		"OpLinkRedeem":                {core.OpLinkRedeem, "link_redeem"},
		"OpLinkConfirm":               {core.OpLinkConfirm, "link_confirm"},
		"OpLinkRevoke":                {core.OpLinkRevoke, "link_revoke"},
		"OpRecordIncidentFloor":       {core.OpRecordIncidentFloor, "record_incident_floor"},
		"OpBindBoardHuman":            {core.OpBindBoardHuman, "bind_board_human"},
		"OpHostCredentialAdd":         {core.OpHostCredentialAdd, "host_credential_add"},
		"OpHostCredentialRevoke":      {core.OpHostCredentialRevoke, "host_credential_revoke"},
		"OpResume":                    {core.OpResume, "resume"},
		"OpWake":                      {core.OpWake, "wake"},
		"OpAppRestartObserved":        {core.OpAppRestartObserved, "app_restart_observed"},
		"OpSetRestartSetting":         {core.OpSetRestartSetting, "set_restart_setting"},
		"OpSetFullBoardSetting":       {core.OpSetFullBoardSetting, "set_full_board_setting"},
		"OpSetDesktopApprovalSetting": {core.OpSetDesktopApprovalSetting, "set_desktop_approval_setting"},
		"OpReadAppRestart":            {core.OpReadAppRestart, "read_app_restart"},
		"OpMailboxFullEpisode":        {core.OpMailboxFullEpisode, "mailbox_full_episode"},
		"OpContactEscalate":           {core.OpContactEscalate, "contact_escalated"},
		"OpClaudeColdObserved":        {core.OpClaudeColdObserved, "claude_cold_observed"},
		"OpClaudeColdNotified":        {core.OpClaudeColdNotified, "claude_cold_notified"},
		"OpClaudeRelayNotified":       {core.OpClaudeRelayNotified, "claude_relay_notified"},
		"OpClaudeRelayResolved":       {core.OpClaudeRelayResolved, "claude_relay_resolved"},
		"OpContactJoin":               {core.OpContactJoin, "contact_joined"},
		"OpContactDiagnosed":          {core.OpContactDiagnosed, "contact_diagnosed"},
		"OpContactHosted":             {core.OpContactHosted, "contact_hosted"},
		"OpContactNotified":           {core.OpContactNotified, "contact_notified"},
		"OpContactResolved":           {core.OpContactResolved, "contact_resolved"},
		"OpStallNotified":             {core.OpStallNotified, "stall_notified"},
		"OpStalledWorkObserved":       {core.OpStalledWorkObserved, "stalled_work_observed"},
		"OpStalledWorkNotified":       {core.OpStalledWorkNotified, "stalled_work_notified"},
		"OpFinishedWakeNotified":      {core.OpFinishedWakeNotified, "finished_wake_notified"},
		"OpFinishedWakeBatchNotified": {core.OpFinishedWakeBatchNotified, "finished_wake_batch_notified"},
		"OpAckBoard":                  {core.OpAckBoard, "check_in"},
		"OpUpdate":                    {core.OpUpdate, "update"},
		"OpSignOff":                   {core.OpSignOff, "sign_off"},
		"OpHeartbeat":                 {core.OpHeartbeat, "heartbeat"},
		"OpSetSlot":                   {core.OpSetSlot, "declare"},
		"OpClearSlot":                 {core.OpClearSlot, "undeclare"},
		"OpSendMessage":               {core.OpSendMessage, "send"},
		"OpQueueUpdate":               {core.OpQueueUpdate, "queue_update"},
		"OpWithdrawMessage":           {core.OpWithdrawMessage, "withdraw_message"},
		"OpClaim":                     {core.OpClaim, "claim"},
		"OpRelease":                   {core.OpRelease, "release"},
		"OpSweep":                     {core.OpSweep, "sweep"},
		"OpMarkDelivered":             {core.OpMarkDelivered, "mark_delivered"},
		"OpOutcomeRead":               {core.OpOutcomeRead, "outcome_read"},
		"OpInitializeReviewRead":      {core.OpInitializeReviewRead, "initialize_review_read"},
		"OpPutBlob":                   {core.OpPutBlob, "put_blob"},
		"OpGrantRole":                 {core.OpGrantRole, "grant_role"},
		"OpPrune":                     {core.OpPrune, "prune"},
		"OpForceRelease":              {core.OpForceRelease, "force_release"},
		"OpSpaceOpen":                 {core.OpSpaceOpen, "open_space"},
		"OpSpaceJoin":                 {core.OpSpaceJoin, "join_space"},
		"OpSpaceLeave":                {core.OpSpaceLeave, "leave_space"},
		"OpSpaceSubscribe":            {core.OpSpaceSubscribe, "watch_space"},
		"OpSpaceExclusive":            {core.OpSpaceExclusive, "lock_space"},
		"OpSpacePost":                 {core.OpSpacePost, "post"},
		"OpSpaceAnnounce":             {core.OpSpaceAnnounce, "announce"},
		"OpSpaceAck":                  {core.OpSpaceAck, "ack_announcement"},
		"OpAdoptAgent":                {core.OpAdoptAgent, "adopt_agent"},
		"OpHostRenamed":               {core.OpHostRenamed, "host_renamed"},
		"OpSpaceRetitle":              {core.OpSpaceRetitle, "retitle_space"},
		// THE EIGHT THIS TABLE DID NOT KNOW ABOUT. It called itself the single
		// authoritative list and omitted these, so renaming any one of them left
		// this test green while every ledger containing it stopped replaying.
		// A hand-maintained list somebody must remember is exactly as good as the
		// memory, which is why the completeness check below now enumerates the
		// package rather than trusting this. Found by the pre-release review.
		"OpActivityCheckpoint":     {core.OpActivityCheckpoint, "activity_checkpoint"},
		"OpRotateAgentCredentials": {core.OpRotateAgentCredentials, "rotate_agent_credentials"},
		"OpBindSession":            {core.OpBindSession, "bind_session"},
		"OpAntigravityBinding":     {core.OpAntigravityBinding, "antigravity_binding"},

		"OpAntigravityApprovalContact": {core.OpAntigravityApprovalContact, "antigravity_approval_contact"},
		"OpAntigravityApprovalCleared": {core.OpAntigravityApprovalCleared, "antigravity_approval_cleared"},
		"OpAntigravityQuotaContact":    {core.OpAntigravityQuotaContact, "antigravity_quota_contact"},
		"OpAntigravityQuotaRetry":      {core.OpAntigravityQuotaRetry, "antigravity_quota_retry"},
		"OpCodexTurnObserved":          {core.OpCodexTurnObserved, "codex_turn_observed"},

		"OpRefreshSessionProcess": {core.OpRefreshSessionProcess, "refresh_session_process"},
		"OpRespond":               {core.OpRespond, "respond"},
		"OpAckMessage":            {core.OpAckMessage, "ack"},
		"OpPruneOwn":              {core.OpPruneOwn, "prune_own"},
		"OpClaimCoordinator":      {core.OpClaimCoordinator, "claim_coordinator"},
		"OpVouchChild":            {core.OpVouchChild, "vouch_child"},
		"OpSpaceForceRelease":     {core.OpSpaceForceRelease, "unlock_space"},
		"OpSpaceAdmit":            {core.OpSpaceAdmit, "admit"},
		"OpSpaceClose":            {core.OpSpaceClose, "close_space"},
		"OpSpaceEvict":            {core.OpSpaceEvict, "evict"},
		"OpSpaceMerge":            {core.OpSpaceMerge, "merge_spaces"},
		// Folding a forked seat back into the one it should have been. The
		// kind is matched by VALUE in Apply, so renaming it stops the fold on
		// every board that has merged one: loudly, unlike a renamed field,
		// but still fatal at boot.
		"OpMergeAgents": {core.OpMergeAgents, "merge_agents"},
		// Relocation and the permission it needs: who moved an agent, and
		// who was allowed to, are exactly what a board must still read back.
		"OpGrantPermission":  {core.OpGrantPermission, "grant_permission"},
		"OpRevokePermission": {core.OpRevokePermission, "revoke_permission"},
		"OpRelocate":         {core.OpRelocate, "relocate"},
		"OpRelocateByHuman":  {core.OpRelocateByHuman, "relocate_by_human"},
	} {
		// FROZEN AGAIN, at new values, and the break was deliberate. 0.0.3 renamed
		// the product to Dibs and its vocabulary with it, and these strings went
		// along, because leaving `register` inside a tool called `register` is the
		// kind of seam that outlives everyone who remembers why. A 0.0.2 ledger
		// therefore cannot be replayed by 0.0.3: the daemon refuses to start and
		// says so, with `verify` and `admin repair-ledger` offered.
		got, want := pair.got, pair.want
		if got != want {
			t.Errorf("%s = %q, must stay %q: every ledger written since 0.0.3 uses "+
				"this value, and Apply matches it by string", name, got, want)
		}
	}
}

// The MESSAGE is on disk too, and was guarded by nothing.
//
// This file froze core.Op's tags by reflection and stopped there, but a Message
// is state, state is a fold over the ledger, and its fields are serialised with
// it. Renaming one is the same silent data loss the whole file exists to stop:
// the op applies, replay reports success, and the field is quietly zero. 0.0.6
// added three of them (`choices`, `grant`, `adopt`), each of which decides what
// approving a request DOES, so a rename would turn an approval into a no-op
// that reports success.
//
// Found by an independent review before release, in the same pass that found
// the two op kinds above.
func TestLedgerMessageFieldNamesAreFrozen(t *testing.T) {
	frozen := map[string]bool{
		"link_mail": true,
		// Additive scoped charter effects and the identity that consented.
		"project_assignment": true, "project_assignment_to": true,
		"project_leave": true, "project_leave_manager": true,
		// Additive durable stall-notice suppression; historical zero is unchanged.
		"stall_notified_declaration_serial": true,
		"finished_wake_notice_serial":       true,
		"claude_relay_session":              true,
		// Additive withdrawal receipt; existing response/progress remain intact.
		"withdrawal_reason": true, "withdrawn_by": true, "superseded_by": true,
		// Additive task queue state: no historical field renamed.
		"request_priority": true, "broadcast": true, "queue_priority": true, "queue_debt": true, "queue_rank": true, "queue_by": true, "queue_changed_at": true, "queue_changed_serial": true, "queue_order_locked": true, "queue_lock_by": true,
		"retain_until": true, // originating response decision, absent on legacy mail
		// The agent an adoption moved this message FROM, set by the fold on the
		// move so read_mail can tell mail an heir was given from mail a reused id
		// inherited. Added in v0.0.7 with the pre-release review's finding that
		// an heir could not read the mail it had just adopted.
		"adopted_from": true,
		// The serial of the adoption, so only the incarnation of a reused name
		// that was actually given the mail can read it through the mark.
		"adopted_serial":        true,
		"prior_adoption_serial": true,
		"merged_sent_serial":    true,
		// A task's steps, what was reported against them, and where it landed.
		"milestones": true, "progress": true, "deliverable": true, "tracked": true,
		"serial": true, "from": true, "to": true, "type": true, "body": true,
		"state": true, "consumed": true, "deadline": true, "response": true,
		"response_window_s": true, "never_delivered_at": true, "contact_escalated_serial": true,
		"delivered_serial": true, "sent_at": true, "delivered_at": true,
		"responded_serial": true, "acked_serial": true, "terminal_at": true,
		"notify_announced_serial": true, "notify_consumption": true,
		"expire_detail": true, "attachments": true,
		"expiry_serial": true, // expiry gets its own position without recording a recipient reply
		// The serial at which the SENDER read the verdict (#76). The notice
		// rebuild after a restart reads it; renamed, every read outcome on the
		// board would be handed back once more on the next start.
		"outcome_read_serial": true,
		"review_read_serial":  true, // independent worker awareness
		// 0.0.6.
		"choices": true, "grant": true, "adopt": true, "merge": true, "recovery": true,
	}
	var declared []string
	mt := reflect.TypeOf(core.Message{})
	for i := range mt.NumField() {
		tag := mt.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		if c := strings.Index(tag, ","); c >= 0 {
			tag = tag[:c]
		}
		if tag == "" {
			continue
		}
		declared = append(declared, tag)
		if !frozen[tag] {
			t.Errorf("core.Message declares json tag %q, which is not frozen here. A "+
				"message is state, and state is a fold over the ledger: renaming this "+
				"later applies cleanly, replays cleanly, and silently zeroes the "+
				"field. Add it deliberately", tag)
		}
	}
	// The fingerprint, for the reason the constant gives: a text sweep can keep
	// the tag and the list in step with each other, and cannot keep either in
	// step with this.
	if got := fingerprint(frozen); got != frozenMessageFingerprint {
		t.Errorf("the frozen message-field list changed.\n"+
			"  got  %s\n  want %s\n\n"+
			"  If you renamed a tag: every ledger written before the change replays\n"+
			"  with that field silently zero, and for `grant` or `adopt` that turns\n"+
			"  an approval into a no-op that reports success. Put the old tag back.\n"+
			"  If you genuinely added a field, this is deliberate: set\n"+
			"    frozenMessageFingerprint = %q", got, frozenMessageFingerprint, got)
	}

	// The other half of the same loss: a field REMOVED is a field that stops
	// being written, and every reader of an older ledger keeps expecting it.
	declaredMsg := map[string]bool{}
	for _, tag := range declared {
		declaredMsg[tag] = true
	}
	for tag := range frozen {
		if !declaredMsg[tag] {
			t.Errorf("frozen message tag %q is no longer declared on core.Message: the fold "+
				"replays every message with that field zero and reports success", tag)
		}
	}
}

// declaredOpTags lists every json tag on core.Op, so the frozen list above is
// checked against the type rather than against whatever the fixture exercised.
func declaredOpTags() []string { return declaredTagsOf(reflect.TypeOf(core.Op{})) }

// declaredAgentTags is the same for the identity an op CARRIES.
//
// core.AgentInfo reaches disk inside `op.agent`, so every one of its tags is
// part of the on-disk format, and until this existed not one of them was
// frozen. repo_dir, repo_remote and repo_roots are the load-bearing case:
// renaming any of them would replay as false on every historical op, and the
// fold would quietly stop being able to tell one repository from another. That
// is the lane_kind failure exactly, in the one struct the guard did not look
// inside.
func declaredAgentTags() []string { return declaredTagsOf(reflect.TypeOf(core.AgentInfo{})) }

func declaredTagsOf(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		if i := strings.Index(tag, ","); i >= 0 {
			tag = tag[:i]
		}
		if tag != "" {
			out = append(out, tag)
		}
	}
	return out
}

// Nested tags are ledger fields too. Freezing only Op.merge_actor would let a
// sweep erase the actor's identity or its process evidence silently on replay.
func TestMergeDecisionFieldsAreFrozen(t *testing.T) {
	cases := []struct {
		name string
		typ  reflect.Type
		want map[string]bool
		hash string
	}{
		{
			"effect", reflect.TypeOf(core.MergeRequest{}),
			map[string]bool{"from": true, "into": true, "fence": true},
			"sha256:6b77fc610761dae9",
		},
		{
			"actor", reflect.TypeOf(core.MergeActor{}),
			map[string]bool{"id": true, "created_serial": true, "authority": true, "evidence": true},
			"sha256:3a4c0404ba1a3b79",
		},
		{"evidence", reflect.TypeOf(core.MergeEvidence{}), map[string]bool{
			"known": true, "live": true, "source": true, "created_serial": true, "host": true, "pid": true, "proc_start": true,
		}, "sha256:8bb087ae0a34eac1"},
		// Additive full-board decision; every existing nested tag stays frozen.
		{"displacement", reflect.TypeOf(core.AgentDisplacement{}), map[string]bool{
			"id": true, "created_serial": true, "last_activity": true, "process": true, "human": true,
		}, "sha256:d37442e859c8b8fd"},
		{"credential tombstone", reflect.TypeOf(core.MergedNonce{}), map[string]bool{
			"from": true, "into": true, "by": true, "serial": true, "displaced": true, "rotated": true,
		}, "sha256:9fdb5d3fdaea9cdf"},
		{"recovery effect", reflect.TypeOf(core.RecoveryRequest{}), map[string]bool{"from": true, "into": true, "source_created_serial": true, "survivor_created_serial": true, "coordinator_created_serial": true, "fence": true}, "sha256:ee4fe1d74c52ca59"},
		{"shared recovery window", reflect.TypeOf(core.SharedRecoveryWindow{}), map[string]bool{"source_opened_serial": true, "survivor_opened_serial": true, "since": true, "observed_at": true}, "sha256:c387b68788a06d3c"},
		{"recovered address", reflect.TypeOf(core.RecoveredAddress{}), map[string]bool{"source": true, "source_created_serial": true, "into": true, "survivor_created_serial": true, "by": true, "serial": true}, "sha256:47da394c6d3234ee"},
		{"inherited declaration", reflect.TypeOf(core.InheritedDeclaration{}), map[string]bool{"source": true, "source_created_serial": true, "host": true, "recovered_serial": true, "updated_at": true, "declaration": true}, "sha256:3973358160c7aa37"},
		{"Codex turn report", reflect.TypeOf(core.CodexTurnReport{}), map[string]bool{
			"session": true, "thread": true, "completed_at": true, "outcome": true, "failures": true,
			"refusal_cause": true, "refusal_notified": true, "host_id": true,
		}, "sha256:fede3eabe2934e2a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := declaredTagsOf(tc.typ)
			if len(got) != len(tc.want) {
				t.Fatalf("merge decision fields changed: %v", got)
			}
			for _, field := range got {
				if !tc.want[field] {
					t.Errorf("unfrozen merge field %q", field)
				}
			}
			if got := fingerprint(tc.want); got != tc.hash {
				t.Fatalf("merge decision fingerprint changed: %s", got)
			}
		})
	}
}
