// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"reflect"
	"slices"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestProjectChartersReplayWithHistoricalConsent(t *testing.T) {
	led, _ := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())
	for _, name := range []string{"manager", "member", "outsider"} {
		apply(t, st, led, &core.Op{Kind: core.OpRegister, Name: name, NewToken: name}, t0)
	}
	created := apply(t, st, led, &core.Op{
		Kind: core.OpProjectCreate, Token: "manager", Name: "tools", ProjectManagers: []string{"manager"},
	}, t0)
	id := created["project_id"].(string)
	apply(t, st, led, &core.Op{Kind: core.OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 1}, t0)
	apply(t, st, led, &core.Op{
		Kind: core.OpProjectPublish, Token: "manager", ProjectID: id, ProjectVersion: 2,
		ProjectCharter: map[string]string{"outside_mail": "via_manager"},
	}, t0)
	message := &core.Op{Kind: core.OpSendMessage, Token: "member", To: "outsider", MsgType: core.MsgNotify, Body: "historical"}
	if err := st.Admit(message); err != nil {
		t.Fatalf("publication rewrote consent during admission: %v", err)
	}
	apply(t, st, led, message, t0)
	apply(t, st, led, &core.Op{Kind: core.OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 2}, t0)
	if err := st.Admit(message); err == nil {
		t.Fatal("accepting version 2 did not change send admission")
	}

	replayed := core.NewState("test", core.DefaultLimits())
	if _, err := led.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if st.Serial != replayed.Serial || !reflect.DeepEqual(st.Projects, replayed.Projects) {
		t.Fatalf("project state differs after replay: live=%v replayed=%v", st.ProjectDirectory(), replayed.ProjectDirectory())
	}
	if !slices.Contains(requiredSnapshotFeatures(replayed), core.FeatureProjectCharters) {
		t.Fatal("a snapshot with projects lacks the project reader fence")
	}
}

func TestProjectManagerRulesReplayAsOneDecision(t *testing.T) {
	led, _ := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())
	for _, name := range []string{"manager", "member"} {
		apply(t, st, led, &core.Op{Kind: core.OpRegister, Name: name, NewToken: name}, t0)
	}
	apply(t, st, led, &core.Op{
		Kind: core.OpRequireV24Features, AgentID: "manager", RequiredFeatures: []string{core.FeatureProjectManagers},
	}, t0)
	created := apply(t, st, led, &core.Op{
		Kind: core.OpProjectCreate, Token: "manager", Name: "tools", ProjectManagers: []string{"manager"},
		ProjectCharter: map[string]string{"assignment": "manager_assigns", "leave": "manager_approves"},
	}, t0)
	id := created["project_id"].(string)
	apply(t, st, led, &core.Op{Kind: core.OpProjectJoin, Token: "member", ProjectID: id, ProjectVersion: 1}, t0)
	assign := &core.Op{Kind: core.OpSendMessage, Token: "manager", To: "member", MsgType: core.MsgRequest, Body: "assigned work"}
	assign.ProjectAssignment = st.ProjectAssignment(assign)
	serial := apply(t, st, led, assign, t0)["msg_serial"].(uint64)
	leave := &core.Op{Kind: core.OpProjectLeave, Token: "member", ProjectID: id}
	st.PrepareProjectMembership(st.Agents["member"], leave, t0)
	ask := apply(t, st, led, leave, t0)["msg_serial"].(uint64)
	before := st.Serial
	apply(t, st, led, &core.Op{Kind: core.OpRespond, Token: "manager", MsgSerial: ask, Disposition: "approve"}, t0)
	if st.Serial != before+1 {
		t.Fatal("leave approval advanced more than one serial")
	}
	replayed := core.NewState("test", core.DefaultLimits())
	if _, err := led.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if st.Serial != replayed.Serial || !reflect.DeepEqual(st.Projects, replayed.Projects) ||
		replayed.ProjectMember(id, "member") || !replayed.Messages[serial].AssignedTo(replayed.Agents["member"]) ||
		replayed.Messages[ask].State != core.MsgStateApproved || replayed.Messages[ask].Owed(t0) ||
		!slices.Contains(requiredSnapshotFeatures(replayed), core.FeatureProjectManagers) {
		t.Fatalf("replay lost project rules or approval: %v", replayed.ProjectDirectory())
	}
}
