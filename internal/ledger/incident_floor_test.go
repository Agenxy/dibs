// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestIncidentFloorWireFieldsStayFrozen(t *testing.T) {
	got := declaredTagsOf(reflect.TypeFor[core.IncidentFloor]())
	slices.Sort(got)
	if !slices.Equal(got, []string{"binding", "number"}) {
		t.Fatalf("incident floor wire fields changed: %v", got)
	}
}

func TestIncidentFloorSurvivesCompactionAndFencesOlderReaders(t *testing.T) {
	l, path := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())
	floor := core.IncidentFloor{Number: 1, Binding: strings.Repeat("a", 32)}
	op := &core.Op{Kind: core.OpRecordIncidentFloor, IncidentFloor: floor, IncidentOffline: true}
	if err := st.Admit(op); err != nil {
		t.Fatal(err)
	}
	apply(t, st, l, op, t0)
	for _, op := range []*core.Op{
		{Kind: core.OpRecordIncidentFloor, IncidentFloor: floor},
		{Kind: core.OpRecordIncidentFloor, IncidentFloor: floor, IncidentOffline: true},
	} {
		if err := st.Admit(op); err == nil {
			t.Fatal("untrusted or nonmonotonic incident operation was admitted")
		}
	}
	l.KeepHistory(time.Hour)
	l.clock = func() time.Time { return t0.Add(2 * time.Hour) }
	if _, err := l.Replay(core.NewState("test", st.Limits)); err != nil {
		t.Fatal(err)
	}
	anchor, present := l.Anchor()
	if !present || !slices.Contains(anchor.Features, core.FeatureIncidentFloor) {
		t.Fatalf("compaction did not preserve the reader boundary: %+v", anchor)
	}
	got := reopen(t, path)
	if got.IncidentFloor == nil || *got.IncidentFloor != floor || got.Serial != 1 {
		t.Fatalf("compaction lost the incident floor: %+v", got.IncidentFloor)
	}
}
