// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "maps"

// One space with both participants has at most five independent empty fields:
// two Membership slices apiece and its queue. Never turn an unbounded set of
// spaces/pending memberships into exponential work on the single writer.
const maxLegacyPreviewEmptyFields = 5

// canonicalPreviewCollections owns only the named preview inputs that gob can
// change from [] to nil. The rest of State remains read-only and shared. This
// is a projection-time copy, never an O(State) normalization during Apply.
// Setters are private to this copy and exist only for bounded old-format
// matching; current encodings always use the initial, canonical nil form.
func (s *State) canonicalPreviewCollections(from, into string) (*State, []func(bool)) {
	copyState := *s
	copyState.Spaces = maps.Clone(s.Spaces)
	var setters []func(bool)
	agents := []string{from}
	if into != from {
		agents = append(agents, into)
	}
	for _, id := range s.channelIDs() {
		space := s.Spaces[id]
		if !mergeSpaceReferences(space, from) && !mergeSpaceReferences(space, into) {
			continue
		}
		copySpace := *space
		copySpace.Members, copySpace.Pending = maps.Clone(space.Members), maps.Clone(space.Pending)
		copyState.Spaces[id] = &copySpace
		if len(copySpace.Queue) == 0 {
			setters = append(setters, previewEmptyField(&copySpace.Queue))
		}
		setters = append(setters, canonicalPreviewMemberships(copySpace.Members, agents)...)
		setters = append(setters, canonicalPreviewMemberships(copySpace.Pending, agents)...)
	}
	return &copyState, setters
}

func canonicalPreviewMemberships(memberships map[string]*Membership, agents []string) []func(bool) {
	var setters []func(bool)
	for _, agent := range agents {
		member := memberships[agent]
		if member == nil {
			continue
		}
		copyMember := *member
		memberships[agent] = &copyMember
		if len(copyMember.Evidence) == 0 {
			setters = append(setters, previewEmptyField(&copyMember.Evidence))
		}
		if len(copyMember.Predicted) == 0 {
			setters = append(setters, previewEmptyField(&copyMember.Predicted))
		}
	}
	return setters
}

func previewEmptyField[T any](field *[]T) func(bool) {
	*field = nil
	return func(empty bool) {
		*field = nil
		if empty {
			*field = []T{}
		}
	}
}

// matchesLegacyPreviewCollections restores only the erased encoding choices,
// never other approval inputs. Too many empty fields fails closed; the caller
// must return its explicit re-preview hint. There is no partial search.
func (s *State) matchesLegacyPreviewCollections(from, into string, matches func(*State) bool) (matched, bounded bool) {
	if matches(s) {
		return true, true
	}
	copyState, setters := s.canonicalPreviewCollections(from, into)
	if len(setters) > maxLegacyPreviewEmptyFields {
		return false, false
	}
	for mask := 0; mask < 1<<len(setters); mask++ {
		for bit, set := range setters {
			set(mask&(1<<bit) != 0)
		}
		if matches(copyState) {
			return true, true
		}
	}
	return false, true
}
