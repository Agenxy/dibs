// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"encoding"
	"encoding/gob"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// The snapshot's field names are FROZEN, and they are the Go names, not the
// json tags.
//
// writeSnapshot encodes core.State with encoding/gob, and gob matches fields
// by their Go identifier. It ignores a field it does not recognise and leaves
// a field it was not sent at zero, with no error either way. So a renamed
// field in anything reachable from State decodes from every snapshot written
// before the rename as zero, the daemon boots, and the verify-on-write check
// cannot see it, because it round-trips through one binary. With the ledger
// compacted after about a day, the snapshot IS the board for everything
// older than that.
//
// TestLedgerFieldNamesAreFrozen guards the json tags, which is what the
// ledger lines use, and AGENTS.md said a Go identifier may be renamed freely.
// That was true of ops and false of state. Found while a mutation of a new
// snapshot field's json tag survived: gob never reads the tag.
//
// Fingerprinted for the same reason as the tag list: a sweep that renames the
// field will happily rename a literal list beside it. Adding a field changes
// the fingerprint too, so a new field takes one deliberate edit here; a
// rename takes that edit plus an answer to "what happens to old snapshots".
func TestSnapshotGoFieldNamesAreFrozen(t *testing.T) {
	names := map[string]bool{}
	gobFieldNames(reflect.TypeFor[core.State](), map[reflect.Type]bool{}, names)
	if len(names) < 50 {
		t.Fatalf("setup: walked only %d fields from core.State; the walk is broken, not the guard", len(names))
	}
	// Traffic adds State.Traffic and 16 names in its four reachable types.
	// Removing those additions restores the preceding 8470c11c2a752407 hash;
	// no previously persisted Go field was renamed or removed.
	// Recovery adds address reservations, inherited history and typed consent.
	// All previously persisted Go names remain unchanged.
	// Desktop approval adds State.DesktopApproval and its Enabled/By/At
	// fields. Removing exactly these four names restores bc63c80a4b1e0eee;
	// every pre-existing persisted Go name remains unchanged.
	// Reader fencing adds only State.RequiredFeatures. Removing that one name
	// restores 2de9989b836a0a0e; all prior snapshot Go names are unchanged.
	// Full-board policy adds State.FullBoardSetting, its Value/By/At, and
	// MergedNonce.Displaced; removing those five restores 4f8a809b0bd50519.
	// Contact diagnosis adds only ContactEscalation.Reason. Removing it
	// restores 82f7dcda94fcbe20; old snapshots decode an empty reason.
	// Finished execution notices add only Message.FinishedWakeNotice. Removing
	// it restores fb5263b37eb09620. Old snapshots have no notice marker.
	// Broadcast legs add only Message.Broadcast. Removing it restores
	// 966858000a72a71e; old snapshots decode ordinary, contact-eligible mail.
	// Antigravity wake enrollment adds only Agent.AntigravityBindingSerial.
	// Removing it restores 4c79f8fd8ce73852. Older rows have no app attestation.
	// Stalled work adds an agent notice receipt and its five fields.
	// Antigravity approval adds the step receipt and its three fields.
	// Headless hosting adds AgentInfo.HostedBy/HostedByCreated and ContactEscalation.HostAgent.
	// The split mailbox budget adds the configured Limits.MaxAcceptedDebt.
	// Codex terminal observations add Agent.CodexTurnReport and its five fields.
	// Removing precisely those six names restores 43b16eb571dbb4b8.
	// Antigravity quota recovery adds Agent.AntigravityQuotaAttempt and
	// seven fields. Removing those eight names restores a319373ffef8dd69.
	// Reattachment vouchers add Agent.VouchedParentCreated only.
	// Removing that name restores 504859e8f0cf0596.
	// Guest mailbox evidence adds only Agent.GuestMailRead.
	// Removing it restores 1a0658d97632ae19.
	// Expiry adds only Message.ExpirySerial. Removing it restores 5cd2d006b067363d.
	// Host credentials add State.HostCredentials and its four record fields.
	// Removing those five restores 61f1323e0eeee77f.
	// Projects add State.Projects and the names on Project, ProjectMember and
	// ProjectDecline. Removing those names restores 4b8d7eec37095f89.
	// Manager rules add eight names for charter rules, assignment and leave.
	// Removing them restores 1e4acf5543d0ce28.
	// Standalone links add State.BoardLinks and eight BoardLink fields.
	// Removing these additions restores 811ba0af349266d3.
	// Linked mail, receipts, and public directory selection extend those records.
	// Removing the added fields restores a0e22f875972fadb.
	// Hive enrollment adds BoardLink.Hive and its three record types.
	// First-refusal notices add only CodexTurnReport.RefusalCause and RefusalNotified.
	// Removing those two names restores f147a3b180368ed0.
	// Cold Claude Desktop contacts add State.ColdClaudeContact and its roster
	// fields. Removing those additions restores 08a9ef7b87d887dd.
	// Cold Claude Desktop asks add their source watermark and recent receipt serials.
	// Relay seats add AgentInfo.ClaudeRelay, Agent.ClaudeRelay,
	// Message.ClaudeRelaySession and the fields of ClaudeRelayEpisode.
	// Joined Claude contact adds a host fence to cold seats and relay episodes.
	// Removing those two names restores 1bcd0877aec34b2f.
	// Services add the map and nine ServiceSender fields, without renaming
	// anything persisted by v0.0.33. The companion check removes only these.
	// Joined Codex terminal observations add only CodexTurnReport.HostID.
	// Credential rotation adds only mailbox custody, generation, commit serial
	// and a retirement class. Removing exactly those restores b0ce4f7b1150b382.
	// Protected startup adds only State.IncidentFloor and its Number/Binding fields.
	// Removing those three names restores 9ce55600576057b6.
	// Operator binding adds State.HumanBinding and the three HumanBinding fields.
	// Removing just those four names restores e1a205c4585a05a8.
	// Seat observations add Agent.SeatHold and its three fields.
	// Removing just those four names restores 7615fe6a5bb74e19.
	// Binding alerts add the seat's private history, binding and receipt mode.
	// Once-only Antigravity approvals and Claude relays add their posting history.
	// Removing the once-only additions restores 4d3cc9f3b06bd062.
	const want = "sha256:ec82a179f9123b33"
	if got := fingerprint(names); got != want {
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		t.Fatalf("snapshot Go field names changed: fingerprint %s, want %s.\n"+
			"A RENAMED or REMOVED field decodes as zero from every existing snapshot, silently. "+
			"Keep the old Go name, or make the daemon refuse old snapshots on purpose. "+
			"An ADDED field is safe: update the fingerprint.\n%s",
			got, want, strings.Join(sorted, "\n"))
	}
	for _, field := range []string{
		"core.Agent.AntigravityApprovalAlert",
		"core.AntigravityApprovalAlert.BindingSerial",
		"core.AntigravityApprovalAlert.Step",
		"core.AntigravityApprovalAlert.ContactSerial",
		"core.Message.ClaudeRelayOffered",
	} {
		delete(names, field)
	}
	if got := fingerprint(names); got != "sha256:4d3cc9f3b06bd062" {
		t.Fatalf("existing snapshot fields changed with specialized contact alerts: %s", got)
	}
	removeContactAlertSnapshotFields(names)
	if got := fingerprint(names); got != "sha256:b9cf7d9ac47d7405" {
		t.Fatalf("existing snapshot fields changed with binding contact alerts: %s", got)
	}
	removeSeatHoldSnapshotFields(names)
	if got := fingerprint(names); got != "sha256:7615fe6a5bb74e19" {
		t.Fatalf("existing snapshot fields changed with seat hold: %s", got)
	}
	removeHumanBindingSnapshotFields(names)
	if got := fingerprint(names); got != "sha256:e1a205c4585a05a8" {
		t.Fatalf("existing snapshot fields changed with the operator binding: %s", got)
	}
	removeIncidentSnapshotFields(names)
	removeAgentCredentialSnapshotFields(names)
	if got := fingerprint(names); got != "sha256:b0ce4f7b1150b382" {
		t.Fatalf("existing snapshot fields changed with credential rotation: %s", got)
	}
	delete(names, "core.CodexTurnReport.HostID")
	if got := fingerprint(names); got != "sha256:de9f8bd5574af941" {
		t.Fatalf("existing snapshot fields changed with the joined Codex host fence: %s", got)
	}
}

func TestServiceSnapshotAddsOnlyItsOwnFields(t *testing.T) {
	names := map[string]bool{}
	gobFieldNames(reflect.TypeFor[core.State](), map[reflect.Type]bool{}, names)
	removeContactAlertSnapshotFields(names)
	removeSeatHoldSnapshotFields(names)
	removeHumanBindingSnapshotFields(names)
	removeIncidentSnapshotFields(names)
	removeAgentCredentialSnapshotFields(names)
	delete(names, "core.CodexTurnReport.HostID") // added after the service fields
	for _, name := range []string{
		"core.State.ServiceSenders", "core.ServiceSender.ID", "core.ServiceSender.Name",
		"core.ServiceSender.Recipients", "core.ServiceSender.RecipientCreated", "core.ServiceSender.Verifier", "core.ServiceSender.Generation",
		"core.ServiceSender.LastSendAt", "core.ServiceSender.LastSendSerial",
		"core.ServiceSender.MayAlertHuman",
	} {
		if !names[name] {
			t.Fatalf("new frozen service field is absent: %s", name)
		}
		delete(names, name)
	}
	if got := fingerprint(names); got != "sha256:e7d01893e10ca61d" {
		t.Fatalf("non-service snapshot fields changed: %s", got)
	}
}

func removeContactAlertSnapshotFields(names map[string]bool) {
	for _, feature := range snapshotFeatures {
		if feature.name == core.FeatureContactBindingNotices {
			for _, name := range feature.fields {
				delete(names, name)
			}
			return
		}
	}
}

func removeSeatHoldSnapshotFields(names map[string]bool) {
	for _, name := range []string{"core.Agent.SeatHold", "core.SeatHold.Method", "core.SeatHold.Serial", "core.SeatHold.Generation"} {
		delete(names, name)
	}
}

func removeHumanBindingSnapshotFields(names map[string]bool) {
	for _, name := range []string{
		"core.State.HumanBinding", "core.HumanBinding.Row", "core.HumanBinding.Created", "core.HumanBinding.Nonce",
	} {
		delete(names, name)
	}
}

func removeIncidentSnapshotFields(names map[string]bool) {
	delete(names, "core.State.IncidentFloor")
	delete(names, "core.IncidentFloor.Number")
	delete(names, "core.IncidentFloor.Binding")
}

func removeAgentCredentialSnapshotFields(names map[string]bool) {
	delete(names, "core.Agent.BridgeCredentialCustody")
	delete(names, "core.Agent.CredentialGeneration")
	delete(names, "core.Agent.CredentialRotationSerial")
	delete(names, "core.MergedNonce.Rotated")
}

// The premise, measured rather than remembered: gob drops a renamed field
// without an error. If this ever fails, the guard above is guarding nothing.
func TestGobDropsARenamedFieldSilently(t *testing.T) {
	type before struct{ AdoptedAt, Kept uint64 }
	type after struct{ AdoptedSerial, Kept uint64 }
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(before{AdoptedAt: 7, Kept: 9}); err != nil {
		t.Fatal(err)
	}
	var got after
	if err := gob.NewDecoder(&buf).Decode(&got); err != nil {
		t.Fatalf("gob refused the rename (%v): the snapshot rule could be relaxed", err)
	}
	if got.AdoptedSerial != 0 || got.Kept != 9 {
		t.Fatalf("decoded %+v; want the renamed field zero and the kept one intact", got)
	}
}

// gobFieldNames records Type.Field for every field gob would encode in t and
// in every struct reachable from it, the way gob itself walks them.
func gobFieldNames(t reflect.Type, seen map[reflect.Type]bool, out map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	if t.Kind() == reflect.Map {
		gobFieldNames(t.Key(), seen, out)
		gobFieldNames(t.Elem(), seen, out)
		return
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return
	}
	seen[t] = true
	// A type that encodes itself (time.Time) is opaque to gob's field matching.
	if t.Implements(reflect.TypeFor[gob.GobEncoder]()) ||
		reflect.PointerTo(t).Implements(reflect.TypeFor[gob.GobEncoder]()) ||
		t.Implements(reflect.TypeFor[encoding.BinaryMarshaler]()) ||
		reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.BinaryMarshaler]()) {
		return
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() || f.Type.Kind() == reflect.Chan || f.Type.Kind() == reflect.Func {
			continue // gob skips these
		}
		out[t.String()+"."+f.Name] = true
		gobFieldNames(f.Type, seen, out)
	}
}
