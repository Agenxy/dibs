// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"fmt"
	"slices"

	"github.com/agenxy/dibs/internal/core"
)

// Snapshot feature names declare what a reader must understand. Version 2
// rejects version-1-only readers before gob can silently discard new fields;
// its feature list lets later readers reject future unknown requirements too.
type snapshotFeature struct {
	name    string
	fields  []string
	present func(*core.State) bool
}

const (
	guestMailReadFeature      = "guest-mail-read/v1"
	mailExpiryReceiptsFeature = "mail-expiry-receipts/v1"
)

var snapshotFeatures = []snapshotFeature{
	{
		name: core.FeatureIncidentFloor,
		fields: []string{
			"core.State.IncidentFloor", "core.IncidentFloor.Number", "core.IncidentFloor.Binding",
		},
		present: func(st *core.State) bool { return st.IncidentFloor != nil },
	},
	{
		name: core.FeatureAgentCredentialPair,
		fields: []string{
			"core.Agent.BridgeCredentialCustody", "core.Agent.CredentialGeneration",
			"core.Agent.CredentialRotationSerial", "core.MergedNonce.Rotated",
		},
		present: (*core.State).HasAgentCredentialData,
	},
	{
		name: core.FeatureServiceSenders,
		fields: []string{
			"core.State.ServiceSenders", "core.ServiceSender.ID", "core.ServiceSender.Name",
			"core.ServiceSender.Recipients", "core.ServiceSender.RecipientCreated",
			"core.ServiceSender.MayAlertHuman",
			"core.ServiceSender.Verifier", "core.ServiceSender.Generation",
			"core.ServiceSender.LastSendAt", "core.ServiceSender.LastSendSerial",
		},
		present: func(st *core.State) bool { return len(st.ServiceSenders) != 0 },
	},
	{
		name:   mailExpiryReceiptsFeature,
		fields: []string{"core.Message.ExpirySerial"},
		present: func(st *core.State) bool {
			for _, message := range st.Messages {
				if message != nil && message.ExpirySerial != 0 {
					return true
				}
			}
			return false
		},
	},
	{
		name:   guestMailReadFeature,
		fields: []string{"core.Agent.GuestMailRead"},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.GuestMailRead {
					return true
				}
			}
			return false
		},
	},
	{
		name:   core.FeatureReattachParentVouch,
		fields: []string{"core.Agent.VouchedParentCreated"},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.VouchedParentCreated != 0 {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureAntigravityQuotaRetry,
		fields: []string{
			"core.Agent.AntigravityQuotaAttempt", "core.AntigravityQuotaAttempt.Serial", "core.AntigravityQuotaAttempt.Binding",
			"core.AntigravityQuotaAttempt.Step", "core.AntigravityQuotaAttempt.At", "core.AntigravityQuotaAttempt.ResetAt",
			"core.AntigravityQuotaAttempt.FailedAt", "core.AntigravityQuotaAttempt.Actor",
		},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.AntigravityQuotaAttempt != nil {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureCodexTurnReports,
		fields: []string{
			"core.Agent.CodexTurnReport", "core.CodexTurnReport.Session", "core.CodexTurnReport.Thread",
			"core.CodexTurnReport.CompletedAt", "core.CodexTurnReport.Outcome", "core.CodexTurnReport.Failures",
		},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.CodexTurnReport != nil {
					return true
				}
			}
			return false
		},
	},
	{
		name:   core.FeatureCodexRefusalNotices,
		fields: []string{"core.CodexTurnReport.RefusalCause", "core.CodexTurnReport.RefusalNotified"},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent == nil || agent.CodexTurnReport == nil {
					continue
				}
				if r := agent.CodexTurnReport; r.RefusalCause != "" || len(r.RefusalNotified) != 0 {
					return true
				}
			}
			return false
		},
	},
	{
		name:   core.FeatureCodexHostTurnReports,
		fields: []string{"core.CodexTurnReport.HostID"},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.CodexTurnReport != nil && agent.CodexTurnReport.HostID != "" {
					return true
				}
			}
			return false
		},
	},
	{
		name:   "headless-hosting-contact/v1",
		fields: []string{"core.AgentInfo.HostedBy", "core.AgentInfo.HostedByCreated", "core.ContactEscalation.HostAgent"},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.Agent != nil && agent.Agent.HostedBy != "" {
					return true
				}
			}
			for _, contact := range st.Contacts {
				if contact != nil && contact.HostAgent != "" {
					return true
				}
			}
			return false
		},
	},
	{
		name: "antigravity-approval-episode/v1",
		fields: []string{
			"core.ContactEscalation.Approval", "core.AntigravityApproval.Conversation",
			"core.AntigravityApproval.Step", "core.AntigravityApproval.ClearedAt",
		},
		present: func(st *core.State) bool {
			for _, contact := range st.Contacts {
				if contact != nil && contact.Approval != nil {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureAntigravityQuota,
		fields: []string{
			"core.ContactEscalation.Quota", "core.AntigravityQuota.Host",
			"core.AntigravityQuota.ResetAt", "core.AntigravityQuota.Seats",
		},
		present: func(st *core.State) bool {
			for _, contact := range st.Contacts {
				if contact != nil && (contact.Quota != nil || contact.Reason == core.ContactAntigravityUnavailable) {
					return true
				}
			}
			return false
		},
	},
	{
		name: "stalled-work-notice/v1",
		fields: []string{
			"core.Agent.StalledWorkNotice", "core.StalledWorkNotice.DeclarationSerial",
			"core.StalledWorkNotice.NoticeSerial", "core.StalledWorkNotice.Session",
			"core.StalledWorkNotice.Host", "core.StalledWorkNotice.ObservedAt",
		},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.StalledWorkNotice != nil {
					return true
				}
			}
			return false
		},
	},
	{
		name:   "antigravity-wake-binding/v1",
		fields: []string{"core.Agent.AntigravityBindingSerial"},
		present: func(st *core.State) bool {
			for _, agent := range st.Agents {
				if agent != nil && agent.AntigravityBindingSerial != 0 {
					return true
				}
			}
			return false
		},
	},
	{
		name:   "finished-wake-notice/v1",
		fields: []string{"core.Message.FinishedWakeNotice"},
		present: func(st *core.State) bool {
			for _, message := range st.Messages {
				if message != nil && message.FinishedWakeNotice != 0 {
					return true
				}
			}
			return false
		},
	},
	{
		// A broadcast leg raises no human contact. An older reader would
		// decode it as ordinary mail and page the person for it.
		name:   "broadcast-leg/v1",
		fields: []string{"core.Message.Broadcast"},
		present: func(st *core.State) bool {
			for _, message := range st.Messages {
				if message != nil && message.Broadcast {
					return true
				}
			}
			return false
		},
	},
	{
		name:   "native-turn-contact-reason/v1",
		fields: []string{"core.ContactEscalation.Reason"},
		present: func(st *core.State) bool {
			for _, contact := range st.Contacts {
				if contact != nil && contact.Reason != "" {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureFullBoardPolicy,
		fields: []string{
			"core.State.FullBoardSetting", "core.FullBoardSetting.Value",
			"core.FullBoardSetting.By", "core.FullBoardSetting.At", "core.MergedNonce.Displaced",
		},
		present: (*core.State).HasFullBoardData,
	},
	{
		name: core.FeatureBoardHumanBind,
		fields: []string{
			"core.State.HumanBinding", "core.HumanBinding.Row", "core.HumanBinding.Created", "core.HumanBinding.Nonce",
		},
		present: func(st *core.State) bool { return st.HumanBinding != nil },
	},
	{
		name:    "ledger-requirements/v1",
		fields:  []string{"core.State.RequiredFeatures"},
		present: func(st *core.State) bool { return len(st.RequiredFeatures) > 0 },
	},
	{
		name: core.FeatureProjectManagers,
		fields: []string{
			"core.Project.Rules", "core.ProjectRules.ManagerAssigns", "core.ProjectRules.ManagerApproves",
			"core.ProjectMember.PendingLeave", "core.Message.ProjectAssignment", "core.Message.ProjectAssignmentTo",
			"core.Message.ProjectLeave", "core.Message.ProjectLeaveManager",
		},
		present: (*core.State).HasProjectManagerData,
	},
	{
		name: core.FeatureProjectCharters,
		fields: []string{
			"core.State.Projects", "core.Project.ID", "core.Project.Name", "core.Project.Repo",
			"core.Project.Managers", "core.Project.Members", "core.Project.Declines",
			"core.Project.Version", "core.Project.Charters",
			"core.ProjectMember.CreatedSerial", "core.ProjectMember.AcceptedVersion", "core.ProjectMember.NotifiedVersion",
			"core.ProjectDecline.CreatedSerial", "core.ProjectDecline.HostID", "core.ProjectDecline.Directory",
		},
		present: func(st *core.State) bool { return len(st.Projects) > 0 },
	},
	{
		name: core.FeatureBoardLinkMail,
		fields: []string{
			"core.State.BoardLinkMail", "core.Message.LinkMail", "core.BoardLinkMail.Sent",
			"core.BoardLinkMail.Pending", "core.BoardLinkMail.Received",
			"core.LinkTransfer.Sequence", "core.LinkTransfer.Origin", "core.LinkTransfer.From", "core.LinkTransfer.To",
			"core.LinkTransfer.Type", "core.LinkTransfer.Body", "core.LinkTransfer.DeadlineSec",
			"core.LinkTransfer.ReplyTo", "core.LinkTransfer.Outcome",
			"core.LinkReceipt.Sequence", "core.LinkReceipt.Serial", "core.LinkReceipt.Refusal", "core.LinkReceipt.Digest",
			"core.LinkedMail.Generation", "core.LinkedMail.Origin", "core.LinkedMail.Sequence", "core.LinkedMail.Outbound",
			"core.LinkedMail.State", "core.LinkedMail.ReceiptSerial", "core.LinkedMail.Refusal",
		},
		present: (*core.State).HasBoardLinkMailData,
	},
	{
		name:    core.FeatureProjectPublicDirectory,
		fields:  []string{"core.Project.PublicMembers"},
		present: (*core.State).HasProjectPublicDirectory,
	},
	{
		name: core.FeatureBoardLinks,
		fields: []string{
			"core.State.BoardLinks", "core.BoardLink.ID", "core.BoardLink.Alias", "core.BoardLink.Remote",
			"core.BoardLink.PeerPin", "core.BoardLink.InviteVerifier", "core.BoardLink.InviteUntil",
			"core.BoardLink.Issuer", "core.BoardLink.Ready",
		},
		present: func(st *core.State) bool { return len(st.BoardLinks) > 0 },
	},
	{
		name: core.FeatureClaudeColdContact,
		fields: []string{
			"core.State.ColdClaudeContact", "core.ClaudeColdContact.Serial", "core.ClaudeColdContact.Since",
			"core.ClaudeColdContact.Seats", "core.ClaudeColdContact.Notices",
			"core.ClaudeColdSeat.Agent", "core.ClaudeColdSeat.CreatedSerial", "core.ClaudeColdSeat.Session",
			"core.ClaudeColdSeat.AppSession",
		},
		present: func(st *core.State) bool { return st.ColdClaudeContact != nil },
	},
	{
		name: core.FeatureClaudeColdAskNotices,
		fields: []string{
			"core.ClaudeColdContact.LastAskSerial", "core.ClaudeColdContact.AskNotices",
		},
		present: func(st *core.State) bool {
			c := st.ColdClaudeContact
			return c != nil && c.LastAskSerial != 0
		},
	},
	{
		name:   core.FeatureClaudeHostContact,
		fields: []string{"core.ClaudeColdSeat.HostID", "core.ClaudeRelayEpisode.HostID"},
		present: func(st *core.State) bool {
			if c := st.ColdClaudeContact; c != nil {
				for _, seat := range c.Seats {
					if seat.HostID != "" {
						return true
					}
				}
			}
			for _, seat := range st.Agents {
				if seat != nil && seat.ClaudeRelay != nil && seat.ClaudeRelay.HostID != "" {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureClaudeRelaySeats,
		fields: []string{
			"core.Agent.ClaudeRelay", "core.AgentInfo.ClaudeRelay", "core.Message.ClaudeRelaySession",
			"core.ClaudeRelayEpisode.SourceSerial", "core.ClaudeRelayEpisode.NoticeSerial",
			"core.ClaudeRelayEpisode.RelayAgent", "core.ClaudeRelayEpisode.RelayCreated",
			"core.ClaudeRelayEpisode.TargetSession", "core.ClaudeRelayEpisode.Resolved",
		},
		present: func(st *core.State) bool {
			for _, a := range st.Agents {
				if a != nil && (a.ClaudeRelay != nil || a.Agent != nil && a.Agent.ClaudeRelay != "") {
					return true
				}
			}
			for _, m := range st.Messages {
				if m != nil && m.ClaudeRelaySession != "" {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureHiveLinks,
		fields: []string{
			"core.BoardLink.Hive",
			"core.HiveBoardLink.Offer", "core.HiveBoardLink.Evidence", "core.HiveBoardLink.AcceptedBy",
			"core.HiveBoardLink.PolicyDigest", "core.HiveBoardLink.ReceiptSerial", "core.HiveBoardLink.Revoked",
			"core.HiveLinkOffer.SourceNode", "core.HiveLinkOffer.TargetNode", "core.HiveLinkOffer.SourcePin",
			"core.HiveLinkOffer.TargetPin", "core.HiveLinkOffer.Nonce", "core.HiveLinkOffer.ExpiresAt",
			"core.HiveLinkEvidence.HiveID", "core.HiveLinkEvidence.LocalGeneration", "core.HiveLinkEvidence.LocalSequence",
			"core.HiveLinkEvidence.PeerGeneration", "core.HiveLinkEvidence.PeerSequence", "core.HiveLinkEvidence.ObservedAt",
			"core.HiveLinkEvidence.RecordsExpireAt",
		},
		present: func(st *core.State) bool {
			for _, link := range st.BoardLinks {
				if link.Hive != nil {
					return true
				}
			}
			return false
		},
	},
	{
		name: core.FeatureHostCredentials,
		fields: []string{
			"core.State.HostCredentials", "core.HostCredential.HostID", "core.HostCredential.Label",
			"core.HostCredential.Verifier", "core.HostCredential.Generation",
		},
		present: func(st *core.State) bool { return len(st.HostCredentials) > 0 },
	},
	{
		name: core.FeatureDesktopApproval,
		fields: []string{
			"core.State.DesktopApproval", "core.DesktopApprovalSetting.Enabled",
			"core.DesktopApprovalSetting.By", "core.DesktopApprovalSetting.At",
		},
		present: func(st *core.State) bool {
			return !st.DesktopApproval.IsZero()
		},
	},
	{
		name: core.FeatureMailboxRecovery,
		fields: []string{
			"core.State.RecoveredAddresses", "core.Agent.InheritedDeclarations", "core.Message.Recovery",
			"core.RecoveredAddress.Source", "core.RecoveredAddress.SourceCreated", "core.RecoveredAddress.Into",
			"core.RecoveredAddress.SurvivorCreated", "core.RecoveredAddress.By", "core.RecoveredAddress.Serial",
			"core.InheritedDeclaration.Source", "core.InheritedDeclaration.SourceCreated", "core.InheritedDeclaration.Host",
			"core.InheritedDeclaration.RecoveredSerial", "core.InheritedDeclaration.UpdatedAt",
			"core.InheritedDeclaration.Declaration",
			"core.RecoveryRequest.From", "core.RecoveryRequest.Into", "core.RecoveryRequest.SourceCreated",
			"core.RecoveryRequest.SurvivorCreated", "core.RecoveryRequest.CoordinatorCreated", "core.RecoveryRequest.Fence",
		},
		present: (*core.State).HasMailboxRecoveryData,
	},
	{
		name:    core.FeatureSeatHold,
		fields:  []string{"core.Agent.SeatHold", "core.SeatHold.Method", "core.SeatHold.Serial", "core.SeatHold.Generation"},
		present: (*core.State).HasSeatHoldData,
	},
	{
		name: core.FeatureContactBindingNotices,
		fields: []string{
			"core.Agent.ContactAlerts", "core.ContactAlertHistory.Binding", "core.ContactAlertHistory.Alerts",
			"core.ContactBinding.HostID", "core.ContactBinding.Session", "core.ContactBinding.Thread",
			"core.ContactBinding.Harness", "core.ContactBinding.Surface",
			"core.ContactEscalation.BindingScoped",
			"core.Agent.AntigravityApprovalAlert", "core.AntigravityApprovalAlert.BindingSerial",
			"core.AntigravityApprovalAlert.Step", "core.AntigravityApprovalAlert.ContactSerial",
			"core.Message.ClaudeRelayOffered",
		},
		present: (*core.State).HasContactAlertData,
	},
}

// configuredSnapshotFields are written into a snapshot and never read back
// from one: loadSnapshot replaces the limits with this daemon's own config, so
// an older reader that drops one of these loses nothing it would have used.
// They need no reader feature, which would only make that reader refuse a
// snapshot it can read correctly. TestLoadedSnapshotKeepsTheConfiguredLimits
// is what makes the claim true; a field belongs here only while it holds.
var configuredSnapshotFields = []string{"core.Limits.BlobMaxAge", "core.Limits.MaxAcceptedDebt"}

func requiredSnapshotFeatures(st *core.State) []string {
	var names []string
	for _, feature := range snapshotFeatures {
		if feature.present(st) {
			names = append(names, feature.name)
		}
	}
	for _, features := range [][]string{st.RequiredFeatures, st.FeatureData()} {
		for _, name := range features {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// MissingReaderFeatures compares this writer's possible ledger and snapshot
// requirements with the fences already durable at the replayed board cut.
// Data from historical unfenced forms is not itself a durable fence.
func (l *Ledger) MissingReaderFeatures(st *core.State) []string {
	writable := core.WritableReaderRequirements()
	for _, feature := range snapshotFeatures {
		// Incident protection already has its own ledger op and is never
		// introduced by upgrading an ordinary legacy board.
		if feature.name != core.FeatureIncidentFloor && feature.name != core.FeatureBoardHumanBind {
			writable = append(writable, feature.name)
		}
	}
	slices.Sort(writable)
	return slices.DeleteFunc(slices.Compact(writable), func(feature string) bool {
		return slices.Contains(st.RequiredFeatures, feature) || slices.Contains(l.anchor.Features, feature)
	})
}

func snapshotHeaderForState(h SnapshotHeader, st *core.State) SnapshotHeader {
	h.Features = requiredSnapshotFeatures(st)
	h.Version = snapshotVersion
	if len(h.Features) > 0 {
		h.Version = featureSnapshotVersion
	}
	return h
}

func validateSnapshotFeatures(h SnapshotHeader) error {
	if h.Version != snapshotVersion && h.Version != featureSnapshotVersion {
		return fmt.Errorf("snapshot version %d is not one this build reads (1 or 2); "+
			"upgrade dibd before opening this board", h.Version)
	}
	if h.Version == snapshotVersion && len(h.Features) > 0 || h.Version == featureSnapshotVersion && len(h.Features) == 0 {
		return fmt.Errorf("snapshot version and declared features disagree; use a build that understands this snapshot")
	}
	seen := map[string]bool{}
	for _, name := range h.Features {
		if seen[name] {
			return fmt.Errorf("snapshot feature %q is declared twice", name)
		}
		seen[name] = true
		declared := slices.ContainsFunc(snapshotFeatures, func(f snapshotFeature) bool { return f.name == name })
		// Recorded inputs and canonical preview encodings add no new State
		// fields. RequiredFeatures keeps their reader fence after compaction;
		// FeatureData also identifies retained new-format preview envelopes.
		if !core.SupportsV17Feature(name) && !core.SupportsReaderRequirement(core.OpRequireV19Features, name) &&
			!snapshotEncodingRequirement(name) && !declared {
			return fmt.Errorf("snapshot requires feature %q; upgrade dibd before opening this board", name)
		}
	}
	return nil
}

// These formats change encodings/recorded inputs, not snapshot field ownership.
// Do not generalize this to every v24 feature: new State fields still need their
// explicit snapshotFeatures coverage entry above.
func snapshotEncodingRequirement(name string) bool {
	switch name {
	case core.FeatureBlobAdmissionInputs, core.FeatureRetentionInputs, core.FeatureFoldInputs,
		core.FeatureCanonicalPreviewCollections, core.FeatureSharedProcessRecovery:
		return true
	default:
		return false
	}
}
