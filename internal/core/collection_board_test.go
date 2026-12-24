// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestBoardSessionArraysHaveOneEmptyShapeAndOwnTheirStorage(t *testing.T) {
	for _, values := range [][]string{nil, {}, {"session-one", "session-two"}} {
		s := NewState("test", DefaultLimits())
		a := &Agent{ID: "worker", Status: StatusActive, SessionAliases: slices.Clone(values), GuessedSessions: slices.Clone(values)}
		s.Agents[a.ID] = a
		board := s.Board()
		row := board["agents"].([]map[string]any)[0]
		sessions := row["sessions"].(map[string]any)
		for _, key := range []string{"aliases", "guessed"} {
			got := sessions[key].([]string)
			encoded, err := json.Marshal(got)
			if err != nil || !slices.Equal(got, values) || string(encoded) == "null" {
				t.Errorf("%s with %v: JSON=%s values=%v err=%v", key, values, encoded, got, err)
			}
			if len(got) > 0 {
				got[0] = "view-mutation"
			}
		}
		if !slices.Equal(a.SessionAliases, values) || !slices.Equal(a.GuessedSessions, values) {
			t.Fatal("mutating a returned board changed the writer's State")
		}
	}
}
