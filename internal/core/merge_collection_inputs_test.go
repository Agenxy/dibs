// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func legacyCollectionFixture() *State {
	s := recoveryState()
	s.Spaces["fixture"] = &Space{
		ID: "fixture", Owner: "source", Queue: []string{},
		Members: map[string]*Membership{"source": {Agent: "source", Evidence: []string{}, Predicted: nil, Score: 0.75}},
	}
	return s
}

func restoreCollectionFixture(t *testing.T, s *State) *State {
	t.Helper()
	var raw bytes.Buffer
	if err := gob.NewEncoder(&raw).Encode(s); err != nil {
		t.Fatal(err)
	}
	var restored State
	if err := gob.NewDecoder(&raw).Decode(&restored); err != nil {
		t.Fatal(err)
	}
	return &restored
}

func TestLegacyPreviewCollectionVariantsPreserveOnlyEncodingAndOwnCopies(t *testing.T) {
	live := legacyCollectionFixture()
	approved := live.MergeFence("source", "survivor", 0)
	restored := restoreCollectionFixture(t, live)
	if restored.MergeFence("source", "survivor", 0) == approved {
		t.Fatal("setup: old encoding did not change across gob snapshot")
	}
	before, err := json.Marshal(restored)
	if err != nil {
		t.Fatal(err)
	}
	match := func(s *State) bool { return s.MergeFence("source", "survivor", 0) == approved }
	if matched, bounded := restored.matchesLegacyPreviewCollections("source", "survivor", match); !matched || !bounded {
		t.Fatal("old approval lost only because gob erased nil/[]", matched, bounded)
	}
	after, err := json.Marshal(restored)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("variant matching changed the writer's State", err)
	}
	restored.Spaces["fixture"].Members["source"].Score = 0.25
	if matched, bounded := restored.matchesLegacyPreviewCollections("source", "survivor", match); matched || !bounded {
		t.Fatal("encoding compatibility accepted a changed non-collection approval input", matched, bounded)
	}
	copyState, setters := live.canonicalPreviewCollections("source", "survivor")
	if len(setters) != 3 || len(copyState.Spaces["fixture"].Members["source"].Evidence) != 0 {
		t.Fatal("wrong named-field inventory", len(setters))
	}
	if live.Spaces["fixture"].Queue == nil || live.Spaces["fixture"].Members["source"].Evidence == nil {
		t.Fatal("canonical projection modified its live source")
	}
}

func TestLegacyPreviewCollectionVariantsFailClosedAboveBound(t *testing.T) {
	s := legacyCollectionFixture()
	s.Spaces["second"] = &Space{ID: "second", Owner: "source", Members: map[string]*Membership{
		"source": {Agent: "source"},
	}}
	calls := 0
	matched, bounded := s.matchesLegacyPreviewCollections("source", "survivor", func(*State) bool {
		calls++
		return false
	})
	if matched || bounded || calls != 1 {
		t.Fatalf("must retain only original strict check, not partially enumerate too many fields: match=%t bounded=%t calls=%d", matched, bounded, calls)
	}
}

func TestLegacyPreviewCollectionVariantsAcceptExactlyFiveEmptyFields(t *testing.T) {
	s := legacyCollectionFixture()
	s.Spaces["fixture"].Members["survivor"] = &Membership{
		Agent: "survivor", Evidence: []string{}, Predicted: []PredFile{},
	}
	_, fields := s.canonicalPreviewCollections("source", "survivor")
	if len(fields) != 5 {
		t.Fatal("setup: expected the exact published empty-field bound", len(fields))
	}
	approved := s.MergeFence("source", "survivor", 0)
	restored := restoreCollectionFixture(t, s)
	matched, bounded := restored.matchesLegacyPreviewCollections("source", "survivor", func(candidate *State) bool {
		return candidate.MergeFence("source", "survivor", 0) == approved
	})
	if !matched || !bounded {
		t.Fatal("the published five-field compatibility case did not survive restoration", matched, bounded)
	}
}

func TestRecordedLegacyPreviewMatchersKeepArrayEncodingButRejectTampering(t *testing.T) {
	live := legacyCollectionFixture()
	live.Agents["source"].LastCoordination = time.Unix(1000, 0).UTC()
	live.Agents["survivor"].LastCoordination = time.Unix(1060, 0).UTC()
	merge := &MergeRequest{From: "source", Into: "survivor"}
	merge.Fence = mergePreviewV2Prefix + live.MergeFence("source", "survivor", 0) + "/" + live.mergeApprovalDigests("source", "survivor", 0)
	recovery := &RecoveryRequest{From: "source", Into: "survivor", Fence: "v3:sha256:" + strings.Repeat("a", 64)}
	recovery.Fence = live.CurrentRecoveryFence(recovery, "survivor", 0)
	t.Logf("fixed historical fixture merge=%s recovery=%s", merge.Fence, recovery.Fence)
	restored := restoreCollectionFixture(t, live)
	if changes := restored.MergeApprovalChanges(merge, 0); len(changes) != 0 {
		t.Fatal("old v2 approval did not survive erased array encoding", changes)
	}
	if !restored.MatchesCurrentRecoveryFence(recovery, "survivor", 0) {
		t.Fatal("old v3 recovery did not survive erased array encoding")
	}
	restored.Spaces["fixture"].Members["source"].Score = 0.25
	if changes := restored.MergeApprovalChanges(merge, 0); len(changes) == 0 {
		t.Fatal("old merge approval accepted a changed membership score")
	}
	if restored.MatchesCurrentRecoveryFence(recovery, "survivor", 0) {
		t.Fatal("old recovery accepted a changed membership score")
	}
}
