// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import "github.com/agenxy/dibs/internal/core"

// Populate every owning type, including structs behind map values and slices.
// A newly reachable field without a real fixture fails the matrix's setup.
func collectionPublicFixture() *core.State {
	s := oldCollectionApprovalState()
	a := s.Agents["source"]
	a.SessionAliases, a.GuessedSessions, a.Permissions = []string{"one"}, []string{"two"}, []string{core.PermQueueOrderLock}
	a.CodexTurnReport = &core.CodexTurnReport{RefusalNotified: []string{"seen"}}
	a.Slots["s1"] = core.Slot{
		ID: "s1", Dirs: []string{"/fixture"}, Refs: []string{"issue:1"}, Holds: []string{"port:12345"},
		Predicted: []core.PredFile{{Path: "fixture.go"}}, Footprints: []core.Footprint{{Files: []core.PredFile{{Path: "fixture.go"}}}},
	}
	s.RestartNotices["source"] = core.RestartNotice{AgentID: "source", CreatedSerial: 1, Slots: []core.RestartSlotRef{{ID: "s1"}}}
	s.ColdClaudeContact = &core.ClaudeColdContact{
		Seats: []core.ClaudeColdSeat{{Agent: "source"}}, Notices: []uint64{1}, AskNotices: []uint64{2},
	}
	s.Contacts[9] = &core.ContactEscalation{Quota: &core.AntigravityQuota{Seats: []string{"source"}}}
	s.BoardLinkMail = map[string]*core.BoardLinkMail{"link": {Pending: []core.LinkTransfer{{Sequence: 1}}}}
	s.ServiceSenders = map[string]core.ServiceSender{"service": {
		ID: "service", Name: "service", Recipients: []string{"source"}, RecipientCreated: map[string]uint64{"source": 1},
	}}
	s.RequiredFeatures = []string{core.FeatureCanonicalPreviewCollections}
	s.Claims = []*core.Claim{{Agent: "source", Path: "/fixture", Host: "h", Mode: core.ClaimShared}}
	space := s.Spaces["fixture"]
	space.Queue, space.Predicted = []string{"survivor"}, []core.PredFile{{Path: "fixture.go"}}
	space.Posts = []core.Post{{Serial: 10, From: "source", Body: "fixture post"}}
	space.Members["source"].Evidence = []string{"fixture evidence"}
	space.Members["source"].Predicted = []core.PredFile{{Path: "fixture.go"}}
	s.Announcements[9] = &core.Announcement{
		Serial: 9, Space: "fixture", From: "survivor", Body: "fixture announcement", State: core.AnnounceOpen,
		Required: map[string]bool{"source": true}, Acked: map[string]bool{}, DepartedUnacked: []string{"departed"},
	}
	for _, m := range s.Messages {
		m.To = "source"
		m.Attachments, m.Choices = []core.Attachment{{Path: "/fixture"}}, []string{"yes"}
		m.Milestones, m.Progress = []string{"stage"}, []core.Progress{{Serial: 1}}
	}
	s.Messages[7].State, s.Messages[7].QueueDebt = core.MsgStateApproved, true
	return s
}

func collectionPublicViews(s *core.State) map[string]any {
	direct := s.MergePlan("source", "survivor", 0)
	space := s.Spaces["fixture"]
	return map[string]any{
		"board": s.Board(), "services": s.ServiceSenderRows(), "projects": s.ProjectDirectory(),
		"links": s.BoardLinkList(t0), "posts": s.PostHistory(space, 50),
		"announcements": s.SpaceHistory(space, "source", 50), "unacked": s.UnackedFor("source"),
		"inbox": s.Inbox("source"), "queue": s.TaskQueue("source"),
		"merge": direct, "approval": s.MergePreviewFence("source", "survivor", direct["fence"].(string)),
		"recovery": s.CurrentRecoveryFence(&core.RecoveryRequest{From: "source", Into: "survivor"}, "survivor", 0),
	}
}
