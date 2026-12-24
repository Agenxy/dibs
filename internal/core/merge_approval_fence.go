// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

const mergePreviewV2Prefix = "merge:v2:"

const (
	mergeIdentities   = "identities"
	mergeDeclarations = "declarations"
	mergeClaimsSpaces = "claims or space memberships"
	mergeWorkEffects  = "owed work or mail effects"
	mergeCredentials  = "credentials"
)

var mergeApprovalInputs = [...]string{
	mergeIdentities, mergeDeclarations, mergeClaimsSpaces, mergeWorkEffects, mergeCredentials,
}

const mergeApprovalDigestSize = sha256.Size * 2

// MergePreviewFence carries the strict direct-commit digest and the ordered
// human-approval commitments in one opaque token. A typed send or approval
// checks only its commitments. Direct execution still checks the entire
// preview, including the mail it shows.
func (s *State) MergePreviewFence(from, into, direct string) string {
	return mergePreviewV3Prefix + direct + "/" + s.currentMergeApprovalDigests(from, into, 0)
}

// MatchesDirectMergeFence also accepts an unchanged preview minted before v2.
func MatchesDirectMergeFence(proposed, current string) bool {
	direct, _, ok := splitMergePreviewFence(current)
	return proposed == current || ok && proposed == direct
}

// MergeApprovalChanges compares only the effect submitted for human review.
// Old pending approvals have a single commitment and cannot name a changed
// category. Keep their strict check until the requester sends a new preview.
func (s *State) MergeApprovalChanges(r *MergeRequest, ignore uint64) []string {
	_, approved, ok := splitMergePreviewFence(r.Fence)
	if !ok {
		matched, _ := s.matchesLegacyPreviewCollections(r.From, r.Into, func(candidate *State) bool {
			return r.Fence == candidate.MergeFence(r.From, r.Into, ignore)
		})
		if matched {
			return nil
		}
		return []string{"inputs covered by the older preview"}
	}
	current := s.currentMergeApprovalDigests(r.From, r.Into, ignore)
	if strings.HasPrefix(r.Fence, mergePreviewV2Prefix) {
		matched, bounded := s.matchesLegacyPreviewCollections(r.From, r.Into, func(candidate *State) bool {
			return approved == candidate.mergeApprovalDigests(r.From, r.Into, ignore)
		})
		if matched {
			return nil
		}
		if !bounded {
			return []string{"older preview has too many erased empty-array fields; call merge_agents(dry_run:true) again"}
		}
		current = s.mergeApprovalDigests(r.From, r.Into, ignore)
	}
	var changes []string
	for i, label := range mergeApprovalInputs {
		start, end := i*mergeApprovalDigestSize, (i+1)*mergeApprovalDigestSize
		if approved[start:end] != current[start:end] {
			changes = append(changes, label)
		}
	}
	return changes
}

// Historical sends rehash after the author's coordination checkpoint. V2/V3
// exclude that checkpoint and the control envelope and preserve the exact
// commitments submitted for the human's review; their prefixes select encoding.
func (s *State) recordedMergeApprovalFence(r *MergeRequest, serial uint64) string {
	if _, _, versioned := splitMergePreviewFence(r.Fence); versioned {
		return r.Fence
	}
	return s.MergeFence(r.From, r.Into, serial)
}

func splitMergePreviewFence(fence string) (direct, approval string, ok bool) {
	versioned, ok := strings.CutPrefix(fence, mergePreviewV2Prefix)
	if !ok {
		versioned, ok = strings.CutPrefix(fence, mergePreviewV3Prefix)
		if !ok {
			return "", "", false
		}
	}
	direct, approval, ok = strings.Cut(versioned, "/")
	valid := ok && validMergeHash(direct) && validMergeHex(approval, len(mergeApprovalInputs)*mergeApprovalDigestSize)
	return direct, approval, valid
}

func validMergeHash(fence string) bool {
	digest, ok := strings.CutPrefix(fence, "sha256:")
	return ok && validMergeHex(digest, mergeApprovalDigestSize)
}

func validMergeHex(digest string, size int) bool {
	if len(digest) != size {
		return false
	}
	for _, c := range digest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (s *State) mergeApprovalDigests(from, into string, ignore uint64) string {
	return s.mergeApprovalDigestsVersion(from, into, ignore, "merge-approval:v2")
}

func (s *State) mergeApprovalDigestsVersion(from, into string, ignore uint64, domain string) string {
	source, survivor := s.Agents[from], s.Agents[into]
	var digests strings.Builder
	digests.Grow(len(mergeApprovalInputs) * mergeApprovalDigestSize)
	for _, label := range mergeApprovalInputs {
		sum := sha256.New()
		enc := newMergeEncoder(sum)
		enc([]string{domain, label, from, into})
		switch label {
		case mergeIdentities:
			enc([]Agent{mergeApprovalIdentity(source), mergeApprovalIdentity(survivor)})
		case mergeDeclarations:
			enc([]any{source.Slots, source.InheritedDeclarations, survivor.Slots, survivor.InheritedDeclarations})
		case mergeClaimsSpaces:
			enc(s.mergeClaims(from, into))
			enc(s.mergeMembershipInputs(from, into))
		case mergeWorkEffects:
			s.encodeMergeApprovalMail(enc, from, into, ignore)
			enc(s.PendingMergeAdoptions(from, into))
		case mergeCredentials:
			enc([]any{source.Token, source.Nonce, source.NonceMinted, survivor.Token, survivor.Nonce, survivor.NonceMinted})
			enc(s.mergeNonces(from, into))
		}
		digests.WriteString(hex.EncodeToString(sum.Sum(nil)))
	}
	return digests.String()
}

func mergeApprovalIdentity(a *Agent) Agent {
	row := *a
	row.Slots, row.InheritedDeclarations = nil, nil
	// A heartbeat, a mail receipt or capacity watermark, and an observed
	// turn leave the approved identities and the merge prerequisites intact.
	row.LastCoordination = time.Time{}
	row.AckedSerial, row.ContactNoticeReadAt, row.TruncatedBefore = 0, 0, 0
	row.StalledWorkNotice, row.CodexTurnReport = nil, nil
	return row
}

func (s *State) encodeMergeApprovalMail(enc func(any), from, into string, ignore uint64) {
	for _, serial := range sortedMessageKeys(s.Messages) {
		if serial == ignore {
			continue
		}
		m := s.Messages[serial]
		switch {
		case mergeApprovalWork(m) && (s.mergeOwnsMail(from, m) || s.mergeOwnsMail(into, m)):
			// Serial identifies immutable content. The verdict, queue
			// and progress serials identify changes to the assigned work.
			// Private text and attachments do not enter a public fingerprint.
			var progress []uint64
			for _, entry := range m.Progress {
				progress = append(progress, entry.Serial)
			}
			enc([]any{
				"work or effect", m.Serial, m.From, m.To, m.State, m.RespondedAt,
				m.QueueChangedSerial, m.PriorAdoptionSerial, progress,
			})
		case s.mergeRewritesSender(from, m):
			enc([]any{"outgoing", m.Serial, m.From, m.To})
		}
	}
}

func mergeApprovalWork(m *Message) bool {
	if m.Grant != "" || m.Adopt != "" || m.RetiresIdentity() {
		return !m.Terminal()
	}
	// An older plain approval can count as owed work without QueueDebt. The
	// fence cannot depend on the wall clock or the time of the next approval.
	return m.DurableDebt() || m.Type == MsgRequest && m.State == MsgStateApproved && m.From != m.To
}
