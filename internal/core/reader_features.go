// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"slices"
	"sort"
	"time"
)

// OpRequireV17Features is a reader-generation boundary. Do not reuse it for features
// introduced after v0.0.17: the next generation needs another unknown kind.
// The minimum version is in the kind so pre-fence readers name it on refusal.
const OpRequireV17Features = "require_dibs_v0.0.17"

// OpRequireV19Features fences changes to the v0.0.19 fold.
const OpRequireV19Features = "require_dibs_v0.0.19"

// OpRequireV20Features fences changes to the v0.0.20 fold.
const OpRequireV20Features = "require_dibs_v0.0.20"

// OpRequireV24Features is understood by v0.0.24 readers. An unknown
// feature in that envelope stops those readers before they apply a later
// operation, even when the board has no retained agent.
const OpRequireV24Features = "require_dibs_v0.0.24"

// Feature names are shared by the writer and snapshot format.
const (
	FeatureDesktopApproval       = "desktop-approval-confirmation/v1"
	FeatureMailboxRecovery       = "mailbox-recovery/v1"
	FeatureRecoveryConsent       = "mailbox-recovery-consent/v3"
	FeatureFullBoardPolicy       = "full-board-policy/v1"
	FeatureUnreadMailbox         = "unread-mailbox-budget/v1"
	FeatureSupersedingSend       = "superseding-send/v1"
	FeatureMailboxEpisode        = "mailbox-full-episode/v1"
	FeatureAntigravityQuota      = "antigravity-quota-contact/v1"
	FeatureAntigravityQuotaRetry = "antigravity-quota-retry/v1"
	FeatureCodexTurnReports      = "codex-terminal-turn/v1"
	FeatureCodexHostTurnReports  = "codex-host-terminal-turn/v1"
	FeatureCodexRefusalNotices   = "codex-refusal-notices/v1"
	FeatureReattachParentVouch   = "reattach-parent-vouch/v1"
	FeatureClaudeColdContact     = "claude-desktop-cold-contact/v1"
	FeatureClaudeColdAskNotices  = "claude-desktop-cold-ask-notices/v1"
	FeatureClaudeRelaySeats      = "claude-desktop-relay-seats/v1"
	FeatureClaudeHostContact     = "claude-desktop-host-contact/v1"
	FeatureBlobAdmissionInputs   = "recorded-blob-inputs/v1"
	FeatureRetentionInputs       = "recorded-retention-inputs/v1"
	FeatureSweepExpiryCutoff     = "sweep-expiry-cutoff/v1"
	FeatureFoldInputs            = "recorded-fold-inputs/v1"
	FeatureContactBindingNotices = "contact-binding-notices/v1"
)

func admitReaderFeatures(op *Op) error {
	if !ReaderRequirement(op.Kind) {
		if len(op.RequiredFeatures) != 0 {
			return errf("E_BAD_ARG", "only the writer's reader-requirement marker carries required_features",
				"invalid reader requirement carrier")
		}
		return nil
	}
	if len(op.RequiredFeatures) == 0 || len(op.RequiredFeatures) > 4 {
		return errf("E_BAD_ARG", "name the required reader features once", "invalid reader requirement count")
	}
	for i, feature := range op.RequiredFeatures {
		if !SupportsReaderRequirement(op.Kind, feature) ||
			i > 0 && op.RequiredFeatures[i-1] >= feature {
			return errf("E_BAD_ARG", "use the supported sorted feature set for this reader generation",
				"invalid reader requirement %q", feature)
		}
	}
	return nil
}

// SupportsV17Feature is reader-format knowledge, shared with ledger decoding.
func SupportsV17Feature(feature string) bool {
	return SupportsReaderRequirement(OpRequireV17Features, feature)
}

var readerRequirements = map[string][]string{
	OpRequireV17Features: {FeatureDesktopApproval, FeatureMailboxRecovery, FeatureRecoveryConsent, FeatureFullBoardPolicy},
	OpRequireV19Features: {
		FeatureUnreadMailbox, FeatureSupersedingSend, FeatureMailboxEpisode, FeatureAntigravityQuota, FeatureCodexTurnReports,
	},
	OpRequireV20Features: {FeatureAntigravityQuotaRetry, FeatureReattachParentVouch},
	OpRequireV24Features: {
		FeatureProjectManagers, FeatureProjectPublicDirectory, FeatureBoardLinks,
		FeatureBoardLinkMail, FeatureHiveLinks, FeatureCodexRefusalNotices, FeatureCodexHostTurnReports,
		FeatureServiceSenders, FeatureBlobAdmissionInputs, FeatureRetentionInputs, FeatureFoldInputs,
		FeatureClaudeColdContact, FeatureClaudeColdAskNotices, FeatureClaudeRelaySeats, FeatureClaudeHostContact,
		FeatureAgentCredentialPair, FeatureCanonicalPreviewCollections, FeatureSeatHold, FeatureSharedProcessRecovery,
		FeatureSweepExpiryCutoff, FeatureContactBindingNotices,
	},
}

// ReaderRequirement identifies ledger reader-generation boundaries.
func ReaderRequirement(kind string) bool {
	_, ok := readerRequirements[kind]
	return ok
}

// SupportsReaderRequirement binds each known feature to its own generation.
func SupportsReaderRequirement(kind, feature string) bool {
	return slices.Contains(readerRequirements[kind], feature)
}

// WritableReaderRequirements returns the fences this build can record. Its
// source is the same registry that admits those fences.
func WritableReaderRequirements() []string {
	var features []string
	for _, names := range readerRequirements {
		features = append(features, names...)
	}
	slices.Sort(features)
	return slices.Compact(features)
}

func (s *State) applyReaderFeatures(op *Op, now time.Time) (Result, []Event, error) {
	changed := false
	for _, feature := range op.RequiredFeatures {
		if !slices.Contains(s.RequiredFeatures, feature) {
			s.RequiredFeatures = append(s.RequiredFeatures, feature)
			changed = true
		}
	}
	if !changed {
		return Result{"ok": true, "changed": false}, nil, nil
	}
	sort.Strings(s.RequiredFeatures)
	events := []Event{}
	s.finish(&events, now)
	return Result{"ok": true, "changed": true}, events, nil
}

// FeatureData is derived from the replayed state, including historical records
// written before requirement markers existed. Reading it never changes history.
func (s *State) FeatureData() []string {
	var features []string
	if s.HasCanonicalPreviewData() {
		features = append(features, FeatureCanonicalPreviewCollections)
	}
	if s.HasSharedRecoveryData() {
		features = append(features, FeatureSharedProcessRecovery)
	}
	if s.HasSeatHoldData() {
		features = append(features, FeatureSeatHold)
	}
	if len(s.ServiceSenders) != 0 {
		features = append(features, FeatureServiceSenders)
	}
	if s.HasFullBoardData() {
		features = append(features, FeatureFullBoardPolicy)
	}
	if !s.DesktopApproval.IsZero() {
		features = append(features, FeatureDesktopApproval)
	}
	if s.HasMailboxRecoveryData() {
		features = append(features, FeatureMailboxRecovery)
	}
	if s.HasContactAlertData() {
		features = append(features, FeatureContactBindingNotices)
	}
	for _, message := range s.Messages {
		if message != nil && message.Recovery.UsesV3Fence() {
			features = append(features, FeatureRecoveryConsent)
			break
		}
	}
	sort.Strings(features)
	return features
}

// HasRecoveryConsentAt is bounded to affected message records. The complete
// census belongs to FeatureData at boot, not every writer operation.
func (s *State) HasRecoveryConsentAt(op *Op, serial uint64) bool {
	if op.Recovery.UsesV3Fence() || s.recoveryConsentMessages([]uint64{serial, op.MsgSerial}) ||
		s.recoveryConsentMessages(op.MsgSerials) {
		return true
	}
	return op.MailboxSerials != nil && s.recoveryConsentMessages(*op.MailboxSerials)
}

func (s *State) recoveryConsentMessages(serials []uint64) bool {
	for _, serial := range serials {
		if message := s.Messages[serial]; message != nil && message.Recovery.UsesV3Fence() {
			return true
		}
	}
	return false
}

// HasMailboxRecoveryData includes consent, inherited history and retained routes.
func (s *State) HasMailboxRecoveryData() bool {
	if len(s.RecoveredAddresses) > 0 {
		return true
	}
	for _, agent := range s.Agents {
		if recoveryAgentData(agent) {
			return true
		}
	}
	for _, message := range s.Messages {
		if recoveryMessageData(message) {
			return true
		}
	}
	return false
}

func recoveryAgentData(agent *Agent) bool {
	return agent != nil && len(agent.InheritedDeclarations) > 0
}

func recoveryMessageData(message *Message) bool {
	return message != nil && message.Recovery != nil
}

// HasMailboxRecoveryAt inspects only the operation's affected records. The
// complete historical census belongs at boot, never on each writer append.
func (s *State) HasMailboxRecoveryAt(op *Op, serial uint64, resultAgentID string) bool {
	if len(s.RecoveredAddresses) > 0 || s.recoveryMessagesAt([]uint64{serial, op.MsgSerial}) ||
		s.recoveryMessagesAt(op.MsgSerials) {
		return true
	}
	if op.MailboxSerials != nil && s.recoveryMessagesAt(*op.MailboxSerials) {
		return true
	}
	named := []string{op.AgentID, op.To, op.MergeInto, op.Adopt, op.Name, op.Space, op.Parent, resultAgentID}
	if s.recoveryAgentsAt(named) {
		return true
	}
	return s.recoveryMessageAgentsAt(op.MsgSerial) ||
		op.Recovery != nil && s.recoveryAgentPair(op.Recovery.From, op.Recovery.Into) ||
		op.Merge != nil && s.recoveryAgentPair(op.Merge.From, op.Merge.Into)
}

func (s *State) recoveryMessagesAt(serials []uint64) bool {
	for _, serial := range serials {
		if recoveryMessageData(s.Messages[serial]) {
			return true
		}
	}
	return false
}

func (s *State) recoveryAgentsAt(ids []string) bool {
	for _, id := range ids {
		if recoveryAgentData(s.Agents[id]) {
			return true
		}
	}
	return false
}

func (s *State) recoveryAgentPair(from, into string) bool {
	return recoveryAgentData(s.Agents[from]) || recoveryAgentData(s.Agents[into])
}

func (s *State) recoveryMessageAgentsAt(serial uint64) bool {
	message := s.Messages[serial]
	if message == nil {
		return false
	}
	if s.recoveryAgentsAt([]string{message.From, message.To, message.Adopt}) {
		return true
	}
	return message.Merge != nil && s.recoveryAgentPair(message.Merge.From, message.Merge.Into)
}
