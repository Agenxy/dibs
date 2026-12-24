// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"bytes"
	"encoding/gob"
	"encoding/json"
	"testing"
)

// These are fresh preview projections, not the frozen historical functions
// selected while replaying an older recorded consent token.
func TestFreshPreviewInputsIgnoreEmptyStateSliceRepresentation(t *testing.T) {
	live := recoveryState()
	live.Spaces["fixture"] = &Space{
		ID: "fixture", Owner: "source", Queue: []string{},
		Members: map[string]*Membership{"source": {Agent: "source", Evidence: []string{}, Predicted: []PredFile{}}},
	}
	var snapshot bytes.Buffer
	if err := gob.NewEncoder(&snapshot).Encode(live); err != nil {
		t.Fatal("setup: gob snapshot", err)
	}
	var restored State
	if err := gob.NewDecoder(&snapshot).Decode(&restored); err != nil {
		t.Fatal("setup: restore gob snapshot", err)
	}
	if restored.Spaces["fixture"].Queue != nil || restored.Spaces["fixture"].Members["source"].Evidence != nil {
		t.Fatal("setup: gob did not erase the chosen empty State slices")
	}
	views := func(s *State) map[string]any {
		direct := s.MergePlan("source", "survivor", 0)
		return map[string]any{
			"merge-preview":    direct,
			"merge-approval":   s.MergePreviewFence("source", "survivor", direct["fence"].(string)),
			"recovery-preview": s.CurrentRecoveryFence(&RecoveryRequest{From: "source", Into: "survivor"}, "survivor", 0),
		}
	}
	before, after := views(live), views(&restored)
	for name, value := range before {
		a, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(after[name])
		if err != nil || !bytes.Equal(a, b) {
			t.Errorf("fresh %s changed only because gob erased empty slices: err=%v\nlive=%s\nrestored=%s", name, err, a, b)
		}
	}
}
