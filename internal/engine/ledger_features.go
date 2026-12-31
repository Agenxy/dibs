// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/mailhistory"
)

func (e *Engine) finishReaderBackstop(
	op *core.Op, result core.Result, before mailhistory.Snapshot, events []core.Event, now time.Time,
) (bool, error) {
	missing := e.missingReaderFeaturesAt(op, result)
	if len(missing) == 0 {
		return false, nil
	}
	// A nested append replaces the native record receipt and reuses capture
	// scratch. The normal predicted path keeps history after the send receipt;
	// only actual fallback consumes this original capture before nesting.
	observed := e.mailSource != nil
	if observed {
		e.mailSource.ObserveMail(before, e.state, op, events)
	}
	if slices.Contains(missing, core.FeatureCanonicalPreviewCollections) {
		if err := e.requireCanonicalPreviewReader(now); err != nil {
			return observed, err
		}
	}
	if err := e.requireReaderFeatures(missing, now); err != nil {
		return observed, err
	}
	slog.Warn("ledger reader requirement backstop", "op", op.Kind, "features", missing)
	return observed, nil
}

// Inspect the actual affected records independently of the pre-append
// prediction. Already-fenced features require no further inspection.
func (e *Engine) missingReaderFeaturesAt(op *core.Op, result core.Result) []string {
	var missing []string
	if !slices.Contains(e.state.RequiredFeatures, core.FeatureCanonicalPreviewCollections) &&
		e.state.HasCanonicalPreviewAt(op, e.state.Serial) {
		missing = append(missing, core.FeatureCanonicalPreviewCollections)
	}
	if !slices.Contains(e.state.RequiredFeatures, core.FeatureFullBoardPolicy) &&
		(op.Displaced != nil || !e.state.FullBoardSetting.IsZero()) {
		missing = append(missing, core.FeatureFullBoardPolicy)
	}
	if !slices.Contains(e.state.RequiredFeatures, core.FeatureDesktopApproval) && !e.state.DesktopApproval.IsZero() {
		missing = append(missing, core.FeatureDesktopApproval)
	}
	if !slices.Contains(e.state.RequiredFeatures, core.FeatureMailboxRecovery) {
		id, _ := result["agent_id"].(string)
		if e.state.HasMailboxRecoveryAt(op, e.state.Serial, id) {
			missing = append(missing, core.FeatureMailboxRecovery)
		}
	}
	if !slices.Contains(e.state.RequiredFeatures, core.FeatureRecoveryConsent) &&
		e.state.HasRecoveryConsentAt(op, e.state.Serial) {
		missing = append(missing, core.FeatureRecoveryConsent)
	}
	return missing
}

func (e *Engine) initializeReaderFeatures(now time.Time) {
	if e.state.HasCanonicalPreviewData() {
		if err := e.requireCanonicalPreviewReader(now); err != nil {
			panic(err)
		}
	}
	if !slices.Contains(e.state.RequiredFeatures, core.FeatureProjectManagers) && e.state.HasProjectManagerData() {
		if err := e.requireProjectManagerReader(now); err != nil {
			panic(err)
		}
	}
	if e.state.HasSharedRecoveryData() {
		if err := e.requireReaderVersion(
			core.OpRequireV24Features, []string{core.FeatureSharedProcessRecovery}, now,
		); err != nil {
			panic(err)
		}
	}
	if e.state.HasSeatHoldData() {
		if err := e.requireReaderVersion(core.OpRequireV24Features, []string{core.FeatureSeatHold}, now); err != nil {
			panic(err)
		}
	}
	if err := e.requireReaderFeatures(e.state.FeatureData(), now); err != nil {
		panic(err)
	}
}

func (e *Engine) requireFeaturesForAppend(op *core.Op, now time.Time) error {
	var features []string
	if op.Displaced != nil || op.CapacityHuman != "" || op.HumanMint || op.Kind == core.OpSetFullBoardSetting {
		features = append(features, core.FeatureFullBoardPolicy)
	}
	if op.Recovery != nil || op.RecoveryActor != nil {
		features = append(features, core.FeatureMailboxRecovery)
	}
	if op.Recovery.UsesV3Fence() || op.RecoveryActor != nil && e.state.HasRecoveryConsentAt(op, 0) {
		features = append(features, core.FeatureRecoveryConsent)
	}
	if op.Kind == core.OpSetDesktopApprovalSetting &&
		(op.SettingValue == "true") != e.state.DesktopApproval.Enabled {
		features = append(features, core.FeatureDesktopApproval)
	}
	if err := e.requireReaderVersion(core.OpRequireV19Features, v19Requirements(op), now); err != nil {
		return err
	}
	if err := e.requireReaderVersion(core.OpRequireV20Features, v20Requirements(op), now); err != nil {
		return err
	}
	features24 := append(v24Requirements(op), e.seatHoldRequirements(op, now)...)
	if err := e.requireReaderVersion(core.OpRequireV24Features, features24, now); err != nil {
		return err
	}
	return e.requireReaderFeatures(features, now)
}

// Refuse an older reader before it can drop a recorded opening or ignore a
// route closure. Retried openings that change nothing require no new marker.
func (e *Engine) seatHoldRequirements(op *core.Op, now time.Time) []string {
	if slices.Contains(e.state.RequiredFeatures, core.FeatureSeatHold) {
		return nil
	}
	if e.state.NeedsSeatHoldFence(op, now) {
		return []string{core.FeatureSeatHold}
	}
	if op.Kind == core.OpUpdate && op.CloseSessionRoute {
		if a := e.credentialAgent(op.Token); a != nil && a.NonceMinted {
			return []string{core.FeatureSeatHold}
		}
	}
	return nil
}

// Stop before appending if a new opening escaped the writer's prediction.
func (e *Engine) checkSeatHoldFence(op *core.Op) {
	if op.RecordSeatHold && !slices.Contains(e.state.RequiredFeatures, core.FeatureSeatHold) &&
		e.state.HasSeatHoldData() {
		panic("seat opening must have a durable reader requirement before append")
	}
}

func v24Requirements(op *core.Op) []string {
	features := agentCredentialRequirements(op)
	if op.Recovery.UsesSharedRecoveryFence() || op.SharedRecoveryWindow != nil {
		features = append(features, core.FeatureSharedProcessRecovery)
	}
	if op.UsesCanonicalPreview() {
		features = append(features, core.FeatureCanonicalPreviewCollections)
	}
	features = append(features, recordedInputRequirements(op)...)
	if op.UsesProjectManagerRules() {
		features = append(features, core.FeatureProjectManagers)
	}
	if report := op.CodexTurnReport; op.Kind == core.OpCodexTurnObserved && report != nil {
		if report.RefusalCause != "" {
			features = append(features, core.FeatureCodexRefusalNotices)
		}
		if report.HostID != "" {
			features = append(features, core.FeatureCodexHostTurnReports)
		}
	}
	if op.Kind == core.OpProjectPublish && op.PublicMembers != nil {
		features = append(features, core.FeatureProjectPublicDirectory)
	}
	switch op.Kind {
	case core.OpServiceAdd, core.OpServiceRevoke, core.OpServiceNotify:
		features = append(features, core.FeatureServiceSenders)
	case core.OpLinkInvite, core.OpLinkPrepare, core.OpLinkRedeem, core.OpLinkConfirm, core.OpLinkRevoke:
		features = append(features, core.FeatureBoardLinks)
	case core.OpLinkEnqueue, core.OpLinkReceive, core.OpLinkRefuse, core.OpLinkReceipt:
		features = append(features, core.FeatureBoardLinkMail)
	case core.OpHiveLinkOffer, core.OpHiveLinkAccept, core.OpHiveLinkConfirm:
		features = append(features, core.FeatureHiveLinks)
	}
	return append(features, claudeContactRequirements(op)...)
}

func recordedInputRequirements(op *core.Op) []string {
	var features []string
	if op.ContactBinding != nil || op.ContactOnce {
		features = append(features, core.FeatureContactBindingNotices)
	}
	if op.Retention != nil {
		features = append(features, core.FeatureRetentionInputs)
	}
	if op.ExpiryCutoff != nil {
		features = append(features, core.FeatureSweepExpiryCutoff)
	}
	if op.Fold != nil {
		features = append(features, core.FeatureFoldInputs)
	}
	if op.Kind == core.OpPutBlob && op.BlobAdmission != nil {
		features = append(features, core.FeatureBlobAdmissionInputs)
	}
	return features
}

func agentCredentialRequirements(op *core.Op) []string {
	if op.BridgeCredentialCustody || op.Kind == core.OpRotateAgentCredentials {
		return []string{core.FeatureAgentCredentialPair}
	}
	return nil
}

func claudeContactRequirements(op *core.Op) []string {
	switch op.Kind {
	case core.OpClaudeColdObserved:
		for _, seat := range op.ColdClaudeSeats {
			if seat.HostID != "" {
				return []string{core.FeatureClaudeColdContact, core.FeatureClaudeHostContact}
			}
		}
		if len(op.ColdClaudeSeats) != 0 {
			return []string{core.FeatureClaudeColdContact}
		}
	case core.OpClaudeColdNotified:
		if op.MsgSerial != 0 {
			return []string{core.FeatureClaudeColdAskNotices}
		}
	case core.OpClaudeRelayNotified:
		if op.Agent != nil && op.Agent.HostID != "" {
			return []string{core.FeatureClaudeHostContact, core.FeatureClaudeRelaySeats}
		}
		return []string{core.FeatureClaudeRelaySeats}
	case core.OpClaudeRelayResolved:
		return []string{core.FeatureClaudeRelaySeats}
	}
	if op.Agent != nil && op.Agent.ClaudeRelay != "" {
		return []string{core.FeatureClaudeRelaySeats}
	}
	return nil
}

func (e *Engine) requireProjectManagerReader(now time.Time) error {
	return e.requireReaderVersion(core.OpRequireV24Features, []string{core.FeatureProjectManagers}, now)
}

func v19Requirements(op *core.Op) []string {
	var current []string
	if op.MailboxUnreadOnly {
		current = append(current, core.FeatureUnreadMailbox)
	}
	if len(op.Supersedes) != 0 {
		current = append(current, core.FeatureSupersedingSend)
	}
	if op.Kind == core.OpMailboxFullEpisode {
		current = append(current, core.FeatureMailboxEpisode)
	}
	if op.Kind == core.OpAntigravityQuotaContact || op.ContactReason == core.ContactAntigravityUnavailable {
		current = append(current, core.FeatureAntigravityQuota)
	}
	if op.Kind == core.OpCodexTurnObserved {
		current = append(current, core.FeatureCodexTurnReports)
	}
	return current
}

func v20Requirements(op *core.Op) []string {
	var current []string
	if op.Kind == core.OpAntigravityQuotaRetry {
		current = append(current, core.FeatureAntigravityQuotaRetry)
	}
	if op.ReattachParentCreated != 0 {
		current = append(current, core.FeatureReattachParentVouch)
	}
	return current
}

func (e *Engine) requireReaderFeatures(features []string, now time.Time) error {
	return e.requireReaderVersion(core.OpRequireV17Features, features, now)
}

func (e *Engine) requireCanonicalPreviewReader(now time.Time) error {
	return e.requireReaderVersion(core.OpRequireV24Features, []string{core.FeatureCanonicalPreviewCollections}, now)
}

func (e *Engine) requireReaderVersion(kind string, features []string, now time.Time) error {
	var missing []string
	for _, feature := range features {
		if !slices.Contains(e.state.RequiredFeatures, feature) {
			missing = append(missing, feature)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sort.Strings(missing)
	op := &core.Op{Kind: kind, RequiredFeatures: missing}
	// Old folds authenticate before diagnosing an unknown actor op. Recording
	// a retained non-closed actor makes their error name the version-bearing
	// kind. The current marker neither acts as that agent nor touches it.
	var ids []string
	for id, agent := range e.state.Agents {
		if agent != nil && agent.Status != core.StatusClosed {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) > 0 {
		op.AgentID = ids[0]
	}
	if err := e.state.Admit(op); err != nil {
		return err
	}
	_, err := e.applyAndLedger(op, now)
	return err
}
