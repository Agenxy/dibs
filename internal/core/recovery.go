// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"fmt"
	"strings"
	"time"
)

const (
	recoveryProposalV2Prefix  = "v2:"
	recoveryConsentV3Prefix   = "v3:"
	recoveryConsentV4Prefix   = "v4:"
	sharedRecoveryFencePrefix = "v5:"
	// New previews follow this alias; recorded version prefixes stay frozen.
	recoveryCurrentFencePrefix = recoveryConsentV4Prefix
)

// RecoveryProposalFence permits the recipient's normal wake/check_in/contact
// while preserving every substantive input. Current eligibility still checks
// status and coordination ordering at both admissions. Session, activation,
// authority, identity, declarations and credentials stay fenced. Source-owned
// incoming mail and source sender rewrites move, so stay fenced too. Survivor
// incoming mail is neither moved nor previewed; its arrival/read/ack cannot
// invalidate the consent that brings the survivor here in the first place.
func (s *State) RecoveryProposalFence(from, into string, ignore uint64) string {
	return recoveryProposalV2Prefix + s.recoveryProposalFence(from, into, ignore, "recovery-proposal:v2", false)
}

// The v1 fold is historical wire format. Its normalization and encoding must
// remain byte-identical: both versions have fixed-input fingerprint guards.
func (s *State) recoveryProposalFence(from, into string, ignore uint64, domain string, survivorMail bool) string {
	return s.mergeFence(from, into, ignore, domain, s.recoveryProposalRows(from, into), survivorMail)
}

func (s *State) recoveryProposalRows(from, into string) []*Agent {
	survivor := *s.Agents[into]
	survivor.LastCoordination = time.Time{}
	survivor.Status, survivor.StaleReason = "", ""
	survivor.StaleSince, survivor.DormantSince = time.Time{}, time.Time{}
	survivor.AckedSerial, survivor.ContactNoticeReadAt = 0, 0
	return []*Agent{s.Agents[from], &survivor}
}

// A send updates its author's coordination checkpoint before recording the
// fence. Replay selects the historical projection from the OP'S recorded
// prefix alone, never from current state, time or build. Current ingress and
// consent use RecoveryFence instead, so a pending v1 proposal requires review.
func (s *State) recordedRecoveryFence(r *RecoveryRequest, proposer string, ignore uint64) string {
	if r.UsesV3Fence() || r.UsesCanonicalFence() || r.UsesSharedRecoveryFence() {
		return s.CurrentRecoveryFence(r, proposer, ignore)
	}
	if proposer != r.Into && !strings.HasPrefix(r.Fence, recoveryProposalV2Prefix) {
		return s.recoveryProposalFence(r.From, r.Into, ignore, "recovery-proposal:v1", true)
	}
	return s.RecoveryFence(r, proposer, ignore)
}

// RecoveryFence selects a recorded projection. Unprefixed survivor requests
// retain their original byte-for-byte merge projection. Later versioned
// fences never change their recorded encoding during replay.
func (s *State) RecoveryFence(r *RecoveryRequest, proposer string, ignore uint64) string {
	if r.UsesV3Fence() || r.UsesCanonicalFence() || r.UsesSharedRecoveryFence() {
		return s.CurrentRecoveryFence(r, proposer, ignore)
	}
	if proposer == r.Into {
		return s.MergeFence(r.From, r.Into, ignore)
	}
	return s.RecoveryProposalFence(r.From, r.Into, ignore)
}

// CurrentRecoveryFence mints canonical v4 for ordinary recovery and uses
// explicit prefixes for historical v3 and shared-process v5. Each binds source
// custody while allowing the survivor's normal activity. Only copied attempt/suppression markers are
// cleared; stored mail, delivery/debt/retention and eligibility stay intact.
// No historical projection is selected from a reader version or current clock.
func (s *State) CurrentRecoveryFence(r *RecoveryRequest, proposer string, ignore uint64) string {
	if r.UsesV3Fence() {
		return s.recoveryConsentFence(r, proposer, ignore, recoveryConsentV3Prefix, "v3")
	}
	canonical, _ := s.canonicalPreviewCollections(r.From, r.Into)
	if r.UsesSharedRecoveryFence() {
		return canonical.recoveryConsentFence(r, proposer, ignore, sharedRecoveryFencePrefix, "v5")
	}
	return canonical.recoveryConsentFence(
		r, proposer, ignore, recoveryCurrentFencePrefix, strings.TrimSuffix(recoveryCurrentFencePrefix, ":"),
	)
}

func (s *State) recoveryConsentFence(
	r *RecoveryRequest, proposer string, ignore uint64, prefix, version string,
) string {
	rows := s.recoveryProposalRows(r.From, r.Into)
	domain := "recovery-self:" + version
	if proposer != r.Into {
		domain = "recovery-proposal:" + version
	}
	return prefix + s.mergeFenceProjection(r.From, r.Into, ignore, domain, rows, false, true)
}

// MatchesCurrentRecoveryFence keeps the recorded v3 projection strict while
// recovering its erased collection encodings within the bounded named set.
func (s *State) MatchesCurrentRecoveryFence(r *RecoveryRequest, proposer string, ignore uint64) bool {
	if r.Fence == s.CurrentRecoveryFence(r, proposer, ignore) {
		return true
	}
	if !r.UsesV3Fence() {
		return false
	}
	matched, _ := s.matchesLegacyPreviewCollections(r.From, r.Into, func(candidate *State) bool {
		return r.Fence == candidate.recoveryConsentFence(r, proposer, ignore, recoveryConsentV3Prefix, "v3")
	})
	return matched
}

// UsesCanonicalFence names the additive v4 recorded recovery format.
func (r *RecoveryRequest) UsesCanonicalFence() bool {
	return r != nil && strings.HasPrefix(r.Fence, recoveryConsentV4Prefix)
}

// UsesV3Fence is shared reader-format knowledge, not an authorization decision.
func (r *RecoveryRequest) UsesV3Fence() bool {
	return r != nil && strings.HasPrefix(r.Fence, recoveryConsentV3Prefix)
}

// RecoveryRequest binds source, survivor and coordinator incarnations. The
// envelope records the first hand's proposal/consent; the other hand must
// approve on the writer. It grants nothing before that approval.
type RecoveryRequest struct {
	From               string `json:"from"`
	Into               string `json:"into"`
	SourceCreated      uint64 `json:"source_created_serial"`
	SurvivorCreated    uint64 `json:"survivor_created_serial"`
	CoordinatorCreated uint64 `json:"coordinator_created_serial"`
	Fence              string `json:"fence"`
}

// InheritedDeclaration is history, deliberately outside Agent.Slots. Nothing
// counting current work, holds or continuations may interpret it as a new claim.
type InheritedDeclaration struct {
	Source          string    `json:"source"`
	SourceCreated   uint64    `json:"source_created_serial"`
	Host            string    `json:"host"`
	RecoveredSerial uint64    `json:"recovered_serial"`
	UpdatedAt       time.Time `json:"updated_at,omitzero"`
	Declaration     Slot      `json:"declaration"`
}

// RecoveredAddress survives source-row retention. Destination incarnation is
// part of the authority: reusing its id must never inherit this mailbox route.
type RecoveredAddress struct {
	Source          string `json:"source"`
	SourceCreated   uint64 `json:"source_created_serial"`
	Into            string `json:"into"`
	SurvivorCreated uint64 `json:"survivor_created_serial"`
	By              string `json:"by"`
	Serial          uint64 `json:"serial"`
}

// MaxInheritedDeclarations retains eight full default declaration sets, without
// truncation. A configured larger single-source allowance still fits.
const MaxInheritedDeclarations = 256

// MaxRecoveredAddresses bounds durable reservations without expiring authority
// when a source row is collected.
const MaxRecoveredAddresses = 4096

// InheritedDeclarationLimit accommodates at least one configured full source.
func (s *State) InheritedDeclarationLimit() int {
	return max(MaxInheritedDeclarations, s.Limits.MaxSlotsPerAgent)
}

// RecoveryEligibility is ingress policy; replay never re-evaluates it.
func (s *State) RecoveryEligibility(
	from, into string, evidence MergeEvidence, sourceHost, survivorHost string,
) error {
	if err := s.MergeSafety(from, into); err != nil {
		return err
	}
	a, b := s.Agents[from], s.Agents[into]
	if !sameRecoveryIdentity(a, b, sourceHost, survivorHost) || !recoverableSource(a) ||
		!b.hasSessionBinding() || b.CurrentSession == "" ||
		!b.LastCoordination.After(a.LastCoordination) || !evidence.Known || evidence.Live {
		return errf("E_RECOVERY_NEEDS_HUMAN",
			"recover with the source credential, or ask human for a reviewed merge; no mailbox changed",
			"recovery needs an unprivileged dormant unbound persistent source and a newer bound survivor "+
				"with matching known host/harness/surface and absent process")
	}
	if err := s.recoveryHistoryCapacity(a, b); err != nil {
		return err
	}
	return s.recoveryAddressCapacity(a, into)
}

func sameRecoveryIdentity(a, b *Agent, sourceHost, survivorHost string) bool {
	return a.Kind == KindPersistent && b.Kind == KindPersistent && a.Agent != nil && b.Agent != nil &&
		sourceHost != "" && sourceHost == survivorHost &&
		a.Agent.Harness != "" && a.Agent.Harness == b.Agent.Harness &&
		a.Agent.Surface != "" && a.Agent.Surface == b.Agent.Surface
}

func recoverableSource(a *Agent) bool {
	return (a.Status == StatusDormant || a.Status == StatusStale) &&
		(a.Role == "" || a.Role == RoleMember) && len(a.Permissions) == 0 &&
		!a.hasSessionBinding() && a.CurrentSession == ""
}

func (s *State) recoveryHistoryCapacity(a, b *Agent) error {
	n := len(a.Slots) + len(a.InheritedDeclarations) + len(b.InheritedDeclarations)
	if n <= s.InheritedDeclarationLimit() {
		return nil
	}
	return errf("E_RECOVERY_HISTORY_FULL",
		"undeclare some of your inherited handles, then preview recover_agent again; source history is intact",
		"recovery would retain %d inherited declarations (%d existing, %d source); limit %d",
		n, len(b.InheritedDeclarations), len(a.Slots)+len(a.InheritedDeclarations), s.InheritedDeclarationLimit())
}

func (s *State) recoveryAddressCapacity(a *Agent, into string) error {
	add := 0
	for _, address := range recoveryAddresses(a) {
		if address == HumanActor || address == RoleCoordinator || address == "dibs" {
			return errf("E_NOT_PERMITTED", "ask human to review the reserved source identity",
				"reserved role address cannot be recovered")
		}
		if _, exists := s.RecoveredAddresses[address]; exists {
			return errf("E_NAME_TAKEN", "ask human to reconcile the reserved recovery address",
				"address %q already reserved", address)
		}
		// Use the same precedence as ingress: exact IDs win, and a retired
		// namesake cannot shadow a live source. A competing stable ID still
		// owns its address even when closed; it must never be redirected.
		id, candidates := s.AgentRef(address)
		if id != "" {
			candidates = []string{id}
		}
		for _, candidate := range candidates {
			if candidate != a.ID && (candidate != into || address == into) {
				return errf("E_AMBIGUOUS_AGENT",
					"choose an unambiguous source address; ask human to reconcile names first",
					"source address %q is shared with %s", address, candidate)
			}
		}
		add++
	}
	if len(s.RecoveredAddresses)+add > MaxRecoveredAddresses {
		return errf("E_RECOVERY_ADDRESS_FULL",
			"ask human to review the board's recovery address budget; nothing changed",
			"recovery address budget %d reached", MaxRecoveredAddresses)
	}
	return nil
}

func recoveryAddresses(a *Agent) []string {
	if a.Name == "" || a.Name == a.ID {
		return []string{a.ID}
	}
	return []string{a.ID, a.Name}
}

// RecoveredRecipient is used ONLY for new mail ingress, never for cleanup or
// historical reads. Chained recoveries are followed within the durable budget.
func (s *State) RecoveredRecipient(address string) (string, error) {
	id := address
	for range MaxRecoveredAddresses + 1 {
		r, ok := s.RecoveredAddresses[id]
		if !ok {
			return id, nil
		}
		a := s.Agents[r.Into]
		if a == nil || a.CreatedSerial != r.SurvivorCreated || a.Retired() {
			// A recovered survivor may itself have been recovered; its durable
			// record remains usable even after its row was collected.
			next, chained := s.RecoveredAddresses[r.Into]
			if !chained || next.SourceCreated != r.SurvivorCreated {
				return "", errf("E_AGENT_CLOSED",
					"ask the coordinator to recover or reconcile the retired destination; do not register another claimant",
					"recovered address %q points to retired %s", address, r.Into)
			}
		}
		id = r.Into
	}
	return "", errf("E_BAD_TARGET", "ask human to reconcile recovery address records", "recovery address cycle")
}

func (s *State) admitRecovery(op *Op) error {
	limit := max(s.Limits.MaxNameBytes, s.Limits.MaxIDBytes)
	if err := boundStrings(limit, "recover_from", []string{op.RecoverFrom}); err != nil {
		return err
	}
	if err := admitRecoveryRequest(op); err != nil {
		return err
	}
	if op.Kind == OpSetSlot {
		if actor := s.AgentByToken(op.Token); actor != nil {
			if _, inherited := actor.InheritedDeclarations[op.SlotID]; inherited {
				return errf("E_INHERITED_SLOT",
					"undeclare this history handle, and declare live work in a new slot explicitly",
					"inherited declarations cannot be silently reactivated")
			}
		}
	}
	if err := s.admitSharedProcessRecovery(op); err != nil {
		return err
	}
	return s.admitRecoveryAddressReuse(op)
}

func admitRecoveryRequest(op *Op) error {
	r := op.Recovery
	if r == nil {
		return nil
	}
	plain := op.Kind == OpSendMessage && op.MsgType == MsgRequest && op.Merge == nil &&
		op.Grant == "" && op.Adopt == "" && len(op.Milestones) == 0
	identified := r.From != "" && r.Into != "" && r.From != r.Into &&
		r.SourceCreated > 0 && r.SurvivorCreated > 0 && r.CoordinatorCreated > 0 && validRecoveryFence(r.Fence)
	if plain && identified {
		return nil
	}
	return errf("E_BAD_ARG", "use recover_agent for a typed recovery request", "invalid recovery request")
}

func validRecoveryFence(fence string) bool {
	switch {
	case strings.HasPrefix(fence, sharedRecoveryFencePrefix):
		fence = strings.TrimPrefix(fence, sharedRecoveryFencePrefix)
	case strings.HasPrefix(fence, recoveryConsentV4Prefix):
		fence = strings.TrimPrefix(fence, recoveryConsentV4Prefix)
	case strings.HasPrefix(fence, recoveryConsentV3Prefix):
		fence = strings.TrimPrefix(fence, recoveryConsentV3Prefix)
	default:
		fence = strings.TrimPrefix(fence, recoveryProposalV2Prefix)
	}
	if len(fence) != 71 || !strings.HasPrefix(fence, "sha256:") {
		return false
	}
	for _, c := range fence[len("sha256:"):] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (s *State) admitRecoveryAddressReuse(op *Op) error {
	if op.Name == "" {
		return nil
	}
	if op.Kind == OpUpdate {
		return s.admitRecoveredName(op, s.AgentByToken(op.Token))
	}
	if op.Kind != OpRegister || s.Agents[s.Nonces[op.Nonce]] != nil {
		return nil
	}
	if _, reserved := s.RecoveredAddresses[agentID(s, op.Name)]; reserved {
		return errf("E_NAME_TAKEN", "choose another identity name; recovered ids stay reserved",
			"registration would reuse a recovered id")
	}
	if _, reserved := s.RecoveredAddresses[op.Name]; reserved {
		return errf("E_NAME_TAKEN", "choose a free name with register(name=…)",
			"name %q is a recovered address", op.Name)
	}
	return nil
}

// Only the authenticated survivor may promote a recovered address to its
// display name. The address remains reserved and continues routing to it.
func (s *State) admitRecoveredName(op *Op, l *Agent) error {
	if _, reserved := s.RecoveredAddresses[op.Name]; !reserved || s.ownsRecoveredName(op, l) {
		return nil
	}
	return errf("E_NAME_TAKEN",
		"choose a free name with update(name=…); you can retake your own recovered name with update(name=…)",
		"name %q is a recovered address", op.Name)
}

func (s *State) ownsRecoveredName(op *Op, l *Agent) bool {
	if op.Kind != OpUpdate || l.Retired() || op.Token == "" || l.Token != op.Token {
		return false
	}
	recovery, ok := s.RecoveredAddresses[op.Name]
	if !ok {
		return false
	}
	// A different incarnation holding this id is still a competing address.
	if old := s.Agents[op.Name]; old != nil && (old.Status != StatusClosed ||
		old.ID != recovery.Source || old.CreatedSerial != recovery.SourceCreated) {
		return false
	}
	id, err := s.RecoveredRecipient(op.Name)
	return err == nil && id == l.ID
}

// RetiresIdentity distinguishes typed retirement effects from ordinary work:
// their approval performs the effect and must never create an owed-work slot.
func (m *Message) RetiresIdentity() bool { return m.Merge != nil || m.Recovery != nil }

// applyRecovery is solely the fold of an already-admitted approval. It makes
// one serial with the response; it does not probe or apply current policy.
func (s *State) applyRecovery(
	r *RecoveryRequest, actor *MergeActor, changedAt map[string]time.Time, now time.Time,
) (Result, []Event) {
	from, into := s.Agents[r.From], s.Agents[r.Into]
	if into.InheritedDeclarations == nil {
		into.InheritedDeclarations = map[string]InheritedDeclaration{}
	}
	n := 0
	put := func(entry InheritedDeclaration) {
		n++
		into.InheritedDeclarations[fmt.Sprintf("inherited:%d:%d", s.Serial+1, n)] = entry
	}
	for _, id := range sortedKeys(from.InheritedDeclarations) {
		put(from.InheritedDeclarations[id])
	}
	for _, id := range sortedKeys(from.Slots) {
		put(InheritedDeclaration{
			Source: from.ID, SourceCreated: from.CreatedSerial, Host: agentHostID(from),
			RecoveredSerial: s.Serial + 1, UpdatedAt: changedAt[id], Declaration: from.Slots[id],
		})
	}
	from.Slots, from.InheritedDeclarations = nil, nil
	if s.RecoveredAddresses == nil {
		s.RecoveredAddresses = map[string]RecoveredAddress{}
	}
	for _, address := range recoveryAddresses(from) {
		s.RecoveredAddresses[address] = RecoveredAddress{
			Source: from.ID, SourceCreated: from.CreatedSerial, Into: into.ID,
			SurvivorCreated: into.CreatedSerial, By: actor.ID, Serial: s.Serial + 1,
		}
	}
	// Recovery never transfers source-only nonce authority, even for an admin.
	negative := *actor
	negative.Authority = "coordinator"
	res, events := s.mergeSupported(from.ID, into.ID, &negative, now)
	res["inherited_declarations"] = n
	return res, events
}
