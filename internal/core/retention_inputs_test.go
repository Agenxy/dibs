// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func TestEverySweepDropInputIsRecorded(t *testing.T) {
	for _, kind := range []string{
		"stale", "dormant", "claim-lease", "claim-life", "consumed", "terminal",
		"announcements", "archive", "dedup-window", "dedup-count", "blob-ttl", "blob-grace", "blob-cap",
	} {
		t.Run(kind, func(t *testing.T) {
			high, low := sweepRetentionLimits(kind)
			now := t0.Add(2 * time.Hour)
			oldHigh, oldLow := sweepRetentionFixture(t, kind, high), sweepRetentionFixture(t, kind, low)
			mustApply(t, oldHigh, &Op{Kind: OpSweep}, now)
			mustApply(t, oldLow, &Op{Kind: OpSweep}, now)
			if retentionStateJSON(t, oldHigh) == retentionStateJSON(t, oldLow) {
				t.Fatal("negative control: changing this legacy limit did not change the fold")
			}
			// Both directions matter: recording must retain the policy that
			// actually dropped data, not simply disable pruning on replay.
			for _, written := range []Limits{high, low} {
				want := sweepRetentionFixture(t, kind, written)
				_, events, err := want.Apply(&Op{Kind: OpSweep}, now)
				if err != nil {
					t.Fatal(err)
				}
				op := &Op{Kind: OpSweep}
				op.Retention = PlanRetentionInputs(op, written)
				for _, current := range []Limits{high, low} {
					got := sweepRetentionFixture(t, kind, current)
					_, gotEvents, err := got.Apply(op, now)
					if err != nil || !reflect.DeepEqual(events, gotEvents) || retentionStateJSON(t, want) != retentionStateJSON(t, got) {
						t.Fatalf("recorded %s changed historical state/events: %v\ngot %s\nwant %s", kind, err, retentionStateJSON(t, got), retentionStateJSON(t, want))
					}
					if got.Limits != current {
						t.Fatal("fold mutated the immutable current admission limits")
					}
				}
			}
		})
	}
}

func sweepRetentionLimits(kind string) (Limits, Limits) {
	high := DefaultLimits()
	high.StaleGrace, high.DormancyMax, high.ArchiveRetention = 24*time.Hour, 24*time.Hour, 24*time.Hour
	high.ClaimLease, high.ClaimMaxLife, high.ConsumedRetention = 24*time.Hour, 24*time.Hour, 24*time.Hour
	high.TerminalRetention, high.AnnouncementRetention, high.DedupPerAgent = 8, 8, 8
	high.BlobStoreBytes = 16
	if kind == "blob-grace" {
		high.BlobGraceWindow, high.BlobStoreBytes = 4*time.Hour, 4
	}
	low := high
	switch kind {
	case "stale":
		low.StaleGrace = time.Minute
	case "dormant":
		low.DormancyMax = time.Minute
	case "claim-lease":
		low.ClaimLease = time.Minute
	case "claim-life":
		low.ClaimMaxLife = time.Minute
	case "consumed":
		low.ConsumedRetention = time.Minute
	case "terminal":
		low.TerminalRetention = 1
	case "announcements":
		low.AnnouncementRetention = 1
	case "archive":
		low.ArchiveRetention = time.Minute
	case "dedup-window":
		low.DedupWindow = time.Minute
	case "dedup-count":
		low.DedupPerAgent = 1
	case "blob-ttl":
		low.BlobTTL = time.Minute
	case "blob-grace":
		low.BlobGraceWindow = 0
	case "blob-cap":
		low.BlobStoreBytes = 4
	}
	return high, low
}

// Unit fixtures make each drop decision independently observable. Native
// admission, encrypted replay and real compaction are covered in ledger tests;
// the engine test separately proves that production actually stamps the inputs.
func sweepRetentionFixture(t *testing.T, kind string, limits Limits) *State {
	t.Helper()
	s := NewState("retention", limits)
	ackReg(t, s, "writer", "writer", t0)
	ackReg(t, s, "reader", "reader", t0)
	switch kind {
	case "stale", "dormant", "archive":
		l := s.Agents["writer"]
		l.Status = map[string]AgentStatus{"stale": StatusStale, "dormant": StatusDormant, "archive": StatusArchived}[kind]
		l.StaleSince, l.DormantSince, l.ArchivedAt = t0, t0, t0
	case "claim-lease", "claim-life":
		s.Claims = []*Claim{{Agent: "writer", Path: "/fixture", Acquired: t0, Renewed: t0}}
	case "consumed", "terminal":
		for n := uint64(1); n <= 3; n++ {
			s.Messages[n] = &Message{
				Serial: n, From: "writer", To: "reader", State: MsgStateAcked,
				Type: MsgNotify, TerminalAt: t0, Consumed: kind == "consumed",
			}
		}
	case "announcements":
		mustApply(t, s, &Op{Kind: OpSpaceOpen, Token: "writer", Space: "history", Text: "history"}, t0)
		for n := uint64(1); n <= 3; n++ {
			s.Announcements[n] = &Announcement{Serial: n, Space: "history", From: "writer", State: AnnounceAcked}
		}
	case "dedup-window", "dedup-count":
		for n := range 3 {
			id := fmt.Sprint(n)
			s.Dedup[dedupKey("writer", id)] = &DedupRec{Agent: "writer", ID: id, At: t0}
		}
	case "blob-ttl", "blob-cap", "blob-grace":
		for n := range 3 {
			if kind == "blob-grace" && n == 2 {
				break
			}
			id := blobID(fmt.Sprint(n))
			s.Blobs[id] = &Blob{ID: id, Size: 4, Owners: map[string]bool{"writer": true}, CreatedAt: t0.Add(time.Duration(n) * time.Minute)}
		}
		if kind == "blob-grace" {
			s.Messages[1] = &Message{
				Serial: 1, From: "writer", To: "reader", Type: MsgNotify, State: MsgStatePending,
				Attachments: []Attachment{{Blob: blobID("0")}},
			}
		}
	}
	return s
}

func retentionStateJSON(t *testing.T, s *State) string {
	t.Helper()
	copy := *s
	copy.Limits = Limits{}
	raw, err := json.Marshal(copy)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
