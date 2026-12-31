// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procexec"
)

// A static property: every persisted field added after the published v0.0.16
// schema must be assigned to a declared reader feature. Conditional marker
// behavior is tested separately through the actual snapshot writer.
func TestEveryNewSnapshotFieldHasADeclaredFeature(t *testing.T) {
	names := map[string]bool{}
	gobFieldNames(reflect.TypeFor[core.State](), map[reflect.Type]bool{}, names)
	assigned := map[string]bool{}
	features := map[string]bool{}
	for _, feature := range snapshotFeatures {
		if feature.name == "" || feature.present == nil || len(feature.fields) == 0 || features[feature.name] {
			t.Fatalf("incomplete feature declaration: %q", feature.name)
		}
		features[feature.name] = true
		for _, field := range feature.fields {
			if !names[field] || assigned[field] {
				t.Fatalf("feature %s assigns a missing or duplicate field: %s", feature.name, field)
			}
			assigned[field] = true
			delete(names, field)
		}
	}
	for _, field := range configuredSnapshotFields {
		if !names[field] || assigned[field] {
			t.Fatalf("configured field is missing or also assigned a feature: %s", field)
		}
		delete(names, field)
	}
	// Exact fingerprint of the published v0.0.16 reachable State fields.
	// Never update this baseline for new fields: assign a feature above.
	if got := fingerprint(names); got != "sha256:a1d51d01f9dc23d0" {
		t.Fatalf("a persisted field has no declared feature, or a v0.0.16 field changed: %s", got)
	}
}

func TestSnapshotHeaderRefusesUnknownFeaturesBeforeDecoding(t *testing.T) {
	for _, header := range []SnapshotHeader{
		{Version: 3},
		{Version: 2, Features: []string{"future-feature/v1"}},
	} {
		dir := t.TempDir()
		box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, SnapshotName)
		raw, err := json.Marshal(header)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(raw, []byte("\nnot encrypted state")...), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, _, err = readSnapshot(path, box)
		if err == nil || !strings.Contains(err.Error(), "upgrade dibd") {
			t.Fatalf("unknown requirement did not refuse with its corrective: %+v %v", header, err)
		}
	}
}

func TestSnapshotFeatureMarkersThroughRealWriter(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*core.State)
		want []string
	}{
		{"untouched", func(*core.State) {}, nil},
		{"recorded blob inputs", func(s *core.State) {
			s.RequiredFeatures = []string{core.FeatureBlobAdmissionInputs}
		}, []string{"ledger-requirements/v1", core.FeatureBlobAdmissionInputs}},
		{"recorded retention inputs", func(s *core.State) {
			s.RequiredFeatures = []string{core.FeatureRetentionInputs}
		}, []string{"ledger-requirements/v1", core.FeatureRetentionInputs}},
		{"recorded fold inputs", func(s *core.State) {
			s.RequiredFeatures = []string{core.FeatureFoldInputs}
		}, []string{"ledger-requirements/v1", core.FeatureFoldInputs}},
		{"mailbox credential rotation", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{CredentialGeneration: 1, BridgeCredentialCustody: true}
		}, []string{core.FeatureAgentCredentialPair}},
		{"contact binding after historical alert pruning", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{ContactAlerts: &core.ContactAlertHistory{
				Binding: core.ContactBinding{Session: "fixture-thread", HostID: "fixture-host"},
				Alerts:  map[core.ContactReason]uint64{"": 2, core.ContactTurnsEnded: 3},
			}}
		}, []string{core.FeatureContactBindingNotices}},
		{"scoped contact receipt after the seat is removed", func(s *core.State) {
			s.Contacts[2] = &core.ContactEscalation{Serial: 2, Recipient: "old-seat", BindingScoped: true}
		}, []string{core.FeatureContactBindingNotices}},
		{"approval history after pruning the contact", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{AntigravityApprovalAlert: &core.AntigravityApprovalAlert{
				BindingSerial: 1, Step: 12, ContactSerial: 3,
			}}
		}, []string{core.FeatureContactBindingNotices}},
		{"the relay notice was pruned but the original mail remains", func(s *core.State) {
			s.Messages[1] = &core.Message{Serial: 1, ClaudeRelayOffered: true}
		}, []string{core.FeatureContactBindingNotices}},
		{"hive link consent", func(s *core.State) {
			s.BoardLinks = map[string]core.BoardLink{
				"generation": {ID: "generation", Hive: &core.HiveBoardLink{AcceptedBy: core.HiveLinkLocalAdmin}},
			}
		}, []string{core.FeatureBoardLinks, core.FeatureHiveLinks}},
		{"mail expiry receipt", func(s *core.State) {
			s.Messages[1] = &core.Message{Serial: 1, State: core.MsgStateExpiredSilent, ExpirySerial: 2}
		}, []string{mailExpiryReceiptsFeature}},
		{"guest mail read", func(s *core.State) {
			s.Agents["guest"] = &core.Agent{GuestMailRead: true}
		}, []string{guestMailReadFeature}},
		{"codex-terminal-turn", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{ID: "worker", CodexTurnReport: &core.CodexTurnReport{
				Session: "session", Thread: "01a10520-0000-7000-8000-000000000025", CompletedAt: t0,
				Outcome: core.CodexTurnModelRefusal, Failures: core.CodexTurnFailureThreshold,
			}}
		}, []string{core.FeatureCodexTurnReports}},
		{"codex refusal episode", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{ID: "worker", CodexTurnReport: &core.CodexTurnReport{
				Session: "session", Thread: "01a10520-0000-7000-8000-000000000025", CompletedAt: t0,
				Outcome: core.CodexTurnModelRefusal, Failures: 1,
				RefusalCause: "cyber_policy", RefusalNotified: []string{"sender"},
			}}
		}, []string{core.FeatureCodexTurnReports, core.FeatureCodexRefusalNotices}},
		{"joined Codex terminal turn", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{ID: "worker", CodexTurnReport: &core.CodexTurnReport{
				Session: "session", Thread: "01a10520-0000-7000-8000-000000000025", HostID: "joined-host", CompletedAt: t0,
				Outcome: core.CodexTurnError, Failures: core.CodexTurnFailureThreshold,
			}}
		}, []string{core.FeatureCodexTurnReports, core.FeatureCodexHostTurnReports}},
		{"antigravity-wake-binding", func(s *core.State) {
			s.Agents["agent"] = &core.Agent{ID: "agent", AntigravityBindingSerial: 1}
		}, []string{"antigravity-wake-binding/v1"}},
		{"finished-exec-notice", func(s *core.State) {
			s.Messages[1] = &core.Message{Serial: 1, FinishedWakeNotice: 2}
		}, []string{"finished-wake-notice/v1"}},
		{"broadcast leg", func(s *core.State) {
			s.Messages[1] = &core.Message{Serial: 1, Broadcast: true}
		}, []string{"broadcast-leg/v1"}},
		{"contact-without-diagnosis", func(s *core.State) {
			s.Contacts[1] = &core.ContactEscalation{Serial: 1}
		}, nil},
		{"contact-with-diagnosis", func(s *core.State) {
			s.Contacts[1] = &core.ContactEscalation{Serial: 1, Reason: core.ContactContextFull}
		}, []string{"native-turn-contact-reason/v1"}},
		{"grouped cold Claude Desktop contact", func(s *core.State) {
			s.ColdClaudeContact = &core.ClaudeColdContact{
				Serial: 1, Since: t0, Notices: []uint64{2},
				Seats: []core.ClaudeColdSeat{{
					Agent: "worker", CreatedSerial: 1, Session: "01a10520-0000-7000-8000-000000000001", AppSession: "local_worker",
				}},
			}
		}, []string{core.FeatureClaudeColdContact}},
		{"joined cold Claude Desktop contact", func(s *core.State) {
			s.ColdClaudeContact = &core.ClaudeColdContact{Seats: []core.ClaudeColdSeat{{HostID: "joined"}}}
		}, []string{core.FeatureClaudeColdContact, core.FeatureClaudeHostContact}},
		{"joined Claude Desktop relay", func(s *core.State) {
			s.Agents["target"] = &core.Agent{ClaudeRelay: &core.ClaudeRelayEpisode{HostID: "joined"}}
		}, []string{core.FeatureClaudeHostContact, core.FeatureClaudeRelaySeats}},
		{"grouped cold Claude Desktop ask receipt", func(s *core.State) {
			s.ColdClaudeContact = &core.ClaudeColdContact{
				Serial: 1, Since: t0, Notices: []uint64{2}, LastAskSerial: 3, AskNotices: []uint64{4},
			}
		}, []string{core.FeatureClaudeColdContact, core.FeatureClaudeColdAskNotices}},
		{"Claude relay opt-in", func(s *core.State) {
			s.Agents["relay"] = &core.Agent{Agent: &core.AgentInfo{ClaudeRelay: core.ClaudeRelayEnabled}}
		}, []string{core.FeatureClaudeRelaySeats}},
		{"Claude relay episode and notice", func(s *core.State) {
			s.Agents["target"] = &core.Agent{ClaudeRelay: &core.ClaudeRelayEpisode{NoticeSerial: 2}}
			s.Messages[2] = &core.Message{Serial: 2, ClaudeRelaySession: "local_fixture"}
		}, []string{core.FeatureClaudeRelaySeats}},
		{"reattachment-parent-vouch", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{VouchedParentCreated: 2}
		}, []string{core.FeatureReattachParentVouch}},
		{"antigravity-quota-retry", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{AntigravityQuotaAttempt: &core.AntigravityQuotaAttempt{
				Serial: 4, Binding: 2, Step: 3, Actor: "sender", FailedAt: t0,
				At: t0.Add(time.Minute), ResetAt: t0.Add(time.Hour),
			}}
		}, []string{core.FeatureAntigravityQuotaRetry}},
		{"antigravity-quota-contact", func(s *core.State) {
			s.Contacts[1] = &core.ContactEscalation{
				Serial: 1,
				Reason: core.ContactAntigravityQuota,
				Quota:  &core.AntigravityQuota{Host: "host", ResetAt: t0.Add(time.Hour), Seats: []string{"worker"}},
			}
		}, []string{core.FeatureAntigravityQuota, "native-turn-contact-reason/v1"}},
		{"antigravity-model-unavailable-contact", func(s *core.State) {
			s.Contacts[1] = &core.ContactEscalation{Serial: 1, Reason: core.ContactAntigravityUnavailable}
		}, []string{core.FeatureAntigravityQuota, "native-turn-contact-reason/v1"}},
		{"hosted-agent", func(s *core.State) {
			s.Agents["worker"] = &core.Agent{Agent: &core.AgentInfo{HostedBy: "hosting", HostedByCreated: 1}}
		}, []string{"headless-hosting-contact/v1"}},
		{"hosted-contact", func(s *core.State) {
			s.Contacts[1] = &core.ContactEscalation{Serial: 1, Reason: core.ContactHeadlessHosted, HostAgent: "hosting"}
		}, []string{"headless-hosting-contact/v1", "native-turn-contact-reason/v1"}},
		{"requirements-after-collection", func(s *core.State) {
			s.RequiredFeatures = []string{core.FeatureMailboxRecovery}
		}, []string{"ledger-requirements/v1", "mailbox-recovery/v1"}},
		{"enabled", func(s *core.State) { s.DesktopApproval.Enabled = true }, []string{"desktop-approval-confirmation/v1"}},
		{"disabled-with-provenance", func(s *core.State) { s.DesktopApproval.By = "human"; s.DesktopApproval.At = t0 }, []string{"desktop-approval-confirmation/v1"}},
		{"recovered-address", func(s *core.State) {
			s.RecoveredAddresses = map[string]core.RecoveredAddress{"source": {Source: "source", Into: "survivor", Serial: 1}}
		}, []string{"mailbox-recovery/v1"}},
		{"inherited-declaration", func(s *core.State) {
			s.Agents["survivor"] = &core.Agent{ID: "survivor", InheritedDeclarations: map[string]core.InheritedDeclaration{"old": {Source: "source", Declaration: core.Slot{Text: "retained history"}}}}
		}, []string{"mailbox-recovery/v1"}},
		{"pending-recovery", func(s *core.State) {
			s.Messages[1] = &core.Message{Serial: 1, Type: core.MsgRequest, Recovery: &core.RecoveryRequest{From: "source", Into: "survivor"}}
		}, []string{"mailbox-recovery/v1"}},
		{"pending-v3-without-marker", func(s *core.State) {
			s.Messages[1] = &core.Message{Serial: 1, Type: core.MsgRequest, Recovery: &core.RecoveryRequest{From: "source", Into: "survivor", Fence: "v3:sha256:" + strings.Repeat("a", 64)}}
		}, []string{"mailbox-recovery/v1", "mailbox-recovery-consent/v3"}},
		{"v3-requirement-after-collection", func(s *core.State) {
			s.RequiredFeatures = []string{"mailbox-recovery-consent/v3"}
		}, []string{"ledger-requirements/v1", "mailbox-recovery-consent/v3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
			if err != nil {
				t.Fatal(err)
			}
			state := core.NewState("test", core.DefaultLimits())
			tc.set(state)
			path := filepath.Join(dir, SnapshotName)
			h := SnapshotHeader{Serial: state.Serial, Node: state.NodeID, Head: genesis, Created: t0}
			if err := writeSnapshot(path, h, state, box); err != nil {
				t.Fatal(err)
			}
			header, got, ok, err := readSnapshot(path, box)
			if err != nil || !ok || !sameState(reflect.ValueOf(state).Elem(), reflect.ValueOf(got).Elem()) {
				t.Fatalf("writer/reader lost state: ok=%v err=%v", ok, err)
			}
			wantVersion := 1
			if len(tc.want) > 0 {
				wantVersion = 2
			}
			if header.Version != wantVersion || !slices.Equal(header.Features, tc.want) {
				t.Fatalf("marker: %+v, want version %d features %v", header, wantVersion, tc.want)
			}
			old := os.Getenv("DIBS_TEST_APPROVAL_OLD_DAEMON")
			if old == "" || wantVersion == 1 {
				return
			}
			for name, data := range map[string]string{"node_id": "test", "local.secret": strings.Repeat("a", 64), "ledger.jsonl": ""} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// A metadata-only old-format control, retaining identical encrypted
			// gob bytes, reproduces pre-marker snapshots such as shipped #530.
			legacy := header
			legacy.Version, legacy.Features = 1, nil
			prefix, err := json.Marshal(legacy)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(append(prefix, '\n'), raw[bytes.IndexByte(raw, '\n')+1:]...), 0o600); err != nil {
				t.Fatal(err)
			}
			// New readers still accept these valid historical snapshots.
			if _, _, _, err := readSnapshot(path, box); err != nil {
				t.Fatalf("rejected a valid legacy snapshot: %v", err)
			}
			preflight := func() ([]byte, error) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := procexec.Command(ctx, old, "-dir", dir, "-check", "-addr", "127.0.0.1:4777")
				cmd.Env = append(os.Environ(), "DIBS_DIR="+dir, "DIBS_NOTIFY=off")
				return cmd.CombinedOutput()
			}
			if output, err := preflight(); err != nil {
				t.Fatalf("old-format control was not readable by the actual old daemon: %v %s", err, output)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			output, err := preflight()
			refusal := strings.Contains(string(output), "snapshot version 2") ||
				tc.name == "mailbox credential rotation" && strings.Contains(string(output), core.FeatureAgentCredentialPair)
			if err == nil || !refusal {
				t.Fatalf("new marker did not refuse the old reader for the intended reason: %v %s", err, output)
			}
			t.Logf("actual old binary: legacy control accepted; feature snapshot refused: %s", output)
		})
	}
}

// The claim configuredSnapshotFields rests on: a snapshot's limits are never
// read, so the daemon's configured limits survive loading one.
func TestLoadedSnapshotKeepsTheConfiguredLimits(t *testing.T) {
	dir := t.TempDir()
	box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	written := core.DefaultLimits()
	written.BlobMaxAge = 2 * time.Hour
	st := core.NewState("test", written)
	if err := writeSnapshot(snapshotPath(path), SnapshotHeader{Serial: st.Serial, Node: st.NodeID}, st, box); err != nil {
		t.Fatal(err)
	}
	configured := core.DefaultLimits()
	configured.BlobMaxAge = 30 * 24 * time.Hour
	loaded := core.NewState("test", configured)
	l := &Ledger{path: path, box: box}
	if _, ok, err := l.loadSnapshot(loaded); err != nil || !ok {
		t.Fatalf("load: %v %v", ok, err)
	}
	if loaded.Limits.BlobMaxAge != configured.BlobMaxAge {
		t.Fatalf("a snapshot's max age %v replaced the configured %v", loaded.Limits.BlobMaxAge, configured.BlobMaxAge)
	}
}
