// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

const mergePreviewV3Prefix = "merge:v3:"

// CurrentMergeFence is the projection used for newly minted previews. The
// historical MergeFence remains the recorded v1 format, byte for byte.
func (s *State) CurrentMergeFence(from, into string, ignore uint64) string {
	canonical, _ := s.canonicalPreviewCollections(from, into)
	rows := []*Agent{canonical.Agents[from], canonical.Agents[into]}
	return canonical.mergeFence(from, into, ignore, "merge:v3", rows, true)
}

func (s *State) currentMergeApprovalDigests(from, into string, ignore uint64) string {
	canonical, _ := s.canonicalPreviewCollections(from, into)
	return canonical.mergeApprovalDigestsVersion(from, into, ignore, "merge-approval:v3")
}

// MatchesCurrentMergeFence retains strict historical previews without making
// any mutable non-collection input negotiable. An over-bound old preview is
// refused by the caller's existing explicit merge_agents re-preview hint.
func (s *State) MatchesCurrentMergeFence(proposed, current, from, into string, ignore uint64) bool {
	if MatchesDirectMergeFence(proposed, current) {
		return true
	}
	matched, _ := s.matchesLegacyPreviewCollections(from, into, func(candidate *State) bool {
		direct := candidate.MergeFence(from, into, ignore)
		legacy := mergePreviewV2Prefix + direct + "/" + candidate.mergeApprovalDigests(from, into, ignore)
		return proposed == direct || proposed == legacy
	})
	return matched
}
